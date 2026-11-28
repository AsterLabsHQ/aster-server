package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

type PermissionGroupUsageQuery struct {
	SourceKind string
	Limit      int
	Cursor     string
}

type PermissionGroupUsagePage struct {
	GroupID    string                       `json:"groupId"`
	Active     bool                         `json:"active"`
	Items      []PermissionGroupUsageSource `json:"items"`
	NextCursor string                       `json:"nextCursor,omitempty"`
}

type PermissionGroupUsageSource struct {
	Kind       string                          `json:"kind"`
	ID         string                          `json:"id"`
	Name       string                          `json:"name"`
	State      string                          `json:"state"`
	Revision   int64                           `json:"revision"`
	References []PermissionGroupUsageReference `json:"references"`
}

type permissionGroupUsagePosition struct {
	Scope string `json:"scope"`
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	State string `json:"state"`
}

func (s *Store) SpacePermissionGroupUsage(ctx context.Context, actor Principal, spaceID, groupID string,
	query PermissionGroupUsageQuery,
) (PermissionGroupUsagePage, error) {
	if actor.IsApplication() {
		return PermissionGroupUsagePage{}, applicationOperationForbidden()
	}
	filter := permissionGroupUsageKindRank(query.SourceKind)
	if filter == 0 && query.SourceKind != "" {
		return PermissionGroupUsagePage{}, invalid("invalid_permission_group_usage_filter", "请选择空间、项目或模板作为引用来源")
	}
	if query.Limit == 0 {
		query.Limit = 20
	}
	if query.Limit < 1 || query.Limit > 50 {
		return PermissionGroupUsagePage{}, invalid("invalid_limit", "每页可检查 1 至 50 个配置来源")
	}
	scope := permissionGroupUsageCursorScope(actor, spaceID, groupID, query.SourceKind)
	position, err := decodePermissionGroupUsageCursor(query.Cursor, scope, query.SourceKind)
	if err != nil {
		return PermissionGroupUsagePage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PermissionGroupUsagePage{}, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return PermissionGroupUsagePage{}, err
	}
	page := PermissionGroupUsagePage{GroupID: groupID, Items: []PermissionGroupUsageSource{}}
	page.Active, err = loadSpacePermissionGroupActive(ctx, tx, actor.TenantID, spaceID, groupID)
	if err != nil {
		return PermissionGroupUsagePage{}, err
	}
	sources, err := queryRows(ctx, tx, scanPermissionGroupUsageSource, permissionGroupUsageSourcesSQL,
		actor.TenantID, spaceID, actor.MemberID, filter, permissionGroupUsageKindRank(position.Kind), position.ID, position.State, query.Limit+1)
	if err != nil {
		return PermissionGroupUsagePage{}, err
	}
	if len(sources) > query.Limit {
		sources = sources[:query.Limit]
		last := sources[len(sources)-1]
		raw, err := json.Marshal(permissionGroupUsagePosition{Scope: scope, Kind: last.Kind, ID: last.ID, State: last.State})
		if err != nil {
			return PermissionGroupUsagePage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	// The cursor advances over inspected sources, including those with no
	// matching references. The lookahead source is inspected on the next page.
	for _, source := range sources {
		references, err := loadPermissionGroupUsageReferences(ctx, tx, actor.TenantID, spaceID, groupID, source)
		if err != nil {
			return PermissionGroupUsagePage{}, err
		}
		if len(references) > 0 {
			source.References = references
			page.Items = append(page.Items, source)
		}
	}
	return page, tx.Commit()
}

func loadSpacePermissionGroupActive(ctx context.Context, tx *sql.Tx, tenantID, spaceID, groupID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT active FROM tenant_permission_groups
		WHERE (tenant_id,id)=($1,$2) AND (space_id IS NULL OR space_id=$3)`, tenantID, groupID, spaceID).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return false, missing("permission_group_not_found", "权限组不存在或无法访问")
	}
	return active, err
}

func permissionGroupUsageKindRank(kind string) int {
	switch kind {
	case "space":
		return 1
	case "project":
		return 2
	case "template":
		return 3
	default:
		return 0
	}
}

func permissionGroupUsageCursorScope(actor Principal, spaceID, groupID, kind string) string {
	parts := []string{"permission_group_usage", actor.TenantID, spaceID, actor.MemberID, groupID, kind}
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func decodePermissionGroupUsageCursor(cursor, scope, kind string) (permissionGroupUsagePosition, error) {
	if cursor == "" {
		return permissionGroupUsagePosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "权限组引用的分页标识无效")
	if len(cursor) > 512 {
		return permissionGroupUsagePosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return permissionGroupUsagePosition{}, invalidCursor
	}
	var position permissionGroupUsagePosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope ||
		permissionGroupUsageKindRank(position.Kind) == 0 || !configIdentifier.MatchString(position.ID) ||
		(kind != "" && position.Kind != kind) {
		return permissionGroupUsagePosition{}, invalidCursor
	}
	activeState := "published"
	if position.Kind == "project" {
		activeState = "current"
	}
	if position.State != "draft" && position.State != activeState {
		return permissionGroupUsagePosition{}, invalidCursor
	}
	return position, nil
}

func scanPermissionGroupUsageSource(row scanner) (PermissionGroupUsageSource, error) {
	var source PermissionGroupUsageSource
	err := row.Scan(&source.Kind, &source.ID, &source.Name, &source.State, &source.Revision)
	return source, err
}

// requireSpaceAdmin is checked in the same snapshot before this query. This
// grants template management within the exact space; projects additionally
// require the same direct administrator membership as requireConfigAdmin.
const permissionGroupUsageSourcesSQL = `WITH manageable_projects AS (
	SELECT p.tenant_id,p.id,p.name,p.current_config_revision FROM projects p
	JOIN project_members member ON (member.tenant_id,member.project_id,member.member_id)=(p.tenant_id,p.id,$3)
	WHERE (p.tenant_id,p.space_id)=($1,$2) AND member.role='admin'
), sources (kind_rank,kind,id,name,state,revision) AS (
	SELECT 1,'space',s.id,s.name,'draft',draft.revision FROM spaces s
	JOIN space_config_drafts draft ON (draft.tenant_id,draft.space_id)=(s.tenant_id,s.id)
	WHERE (s.tenant_id,s.id)=($1,$2)
	UNION ALL
	SELECT 1,'space',s.id,s.name,'published',head.revision FROM spaces s
	JOIN LATERAL (SELECT release.revision FROM space_config_releases release
		WHERE (release.tenant_id,release.space_id)=(s.tenant_id,s.id) ORDER BY release.revision DESC LIMIT 1) head ON true
	WHERE (s.tenant_id,s.id)=($1,$2)
	UNION ALL
	SELECT 2,'project',p.id,p.name,'draft',draft.revision FROM manageable_projects p
	JOIN project_definition_drafts draft ON (draft.tenant_id,draft.project_id)=(p.tenant_id,p.id)
	UNION ALL
	SELECT 2,'project',p.id,p.name,'current',p.current_config_revision FROM manageable_projects p
	WHERE p.current_config_revision IS NOT NULL
	UNION ALL
	SELECT 3,'template',t.id,draft.name,'draft',draft.draft_revision FROM project_templates t
	JOIN project_template_drafts draft ON (draft.tenant_id,draft.template_id,draft.space_id)=(t.tenant_id,t.id,t.space_id)
	WHERE (t.tenant_id,t.space_id)=($1,$2)
	UNION ALL
	SELECT 3,'template',t.id,head.name,'published',head.revision FROM project_templates t
	JOIN project_template_revisions head ON (head.tenant_id,head.template_id,head.space_id,head.revision)=
		(t.tenant_id,t.id,t.space_id,t.current_revision)
	WHERE (t.tenant_id,t.space_id)=($1,$2)
)
SELECT kind,id,name,state,revision FROM sources
WHERE ($4::integer=0 OR kind_rank=$4)
	AND (kind_rank,id COLLATE "C",state COLLATE "C") > ($5::integer,$6::text COLLATE "C",$7::text COLLATE "C")
ORDER BY kind_rank,id COLLATE "C",state COLLATE "C" LIMIT $8`
