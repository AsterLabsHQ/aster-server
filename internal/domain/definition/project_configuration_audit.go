package definition

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"ones.local/backend/internal/contracts/definitioncontract"
)

type ProjectConfigurationAuditQuery = SpaceAuditQuery

type ProjectConfigurationAuditEntry struct {
	ID         string             `json:"id"`
	Type       string             `json:"type"`
	OccurredAt time.Time          `json:"occurredAt"`
	Actor      SpaceAuditActor    `json:"actor"`
	Resource   SpaceAuditResource `json:"resource"`
}

type ProjectConfigurationAuditPage struct {
	Items      []ProjectConfigurationAuditEntry `json:"items"`
	NextCursor string                           `json:"nextCursor,omitempty"`
}

type ProjectConfigurationAuditDetail struct {
	ProjectConfigurationAuditEntry
	Details map[string]any `json:"details"`
}

func (s *Service) ProjectConfigurationAudit(ctx context.Context, actor Actor, projectID string,
	query ProjectConfigurationAuditQuery,
) (ProjectConfigurationAuditPage, error) {
	if actor.IsApplication() {
		return ProjectConfigurationAuditPage{}, applicationOperationForbidden()
	}
	query, err := normalizeProjectConfigurationAuditQuery(query)
	if err != nil {
		return ProjectConfigurationAuditPage{}, err
	}
	scope := projectConfigurationAuditCursorScope(actor, projectID, query)
	position, err := decodeSpaceAuditPosition(query.Cursor, scope)
	if err != nil {
		return ProjectConfigurationAuditPage{}, invalid("invalid_cursor", "项目配置操作日志的分页标识无效")
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (ProjectConfigurationAuditPage, error) {
		authorization, err := projectAuthorizationContext(tx, actor, projectID, "configuration_audit.read_project")
		if err != nil {
			return ProjectConfigurationAuditPage{}, err
		}
		if _, err := requireConfigAdmin(ctx, authorization.Transaction(), actor, authorization.ProjectID(), false); err != nil {
			return ProjectConfigurationAuditPage{}, err
		}
		rows, err := tx.QueryContext(ctx, projectConfigurationAuditListSQL,
			actor.TenantID(), projectID, query.EventType, query.ActorMemberID, query.From,
			query.To, position.At, position.ID, query.Limit+1)
		items, err := querySpaceRows(rows, err, func(row scanner) (ProjectConfigurationAuditEntry, error) {
			var entry ProjectConfigurationAuditEntry
			err := scanProjectConfigurationAuditEntry(row, &entry)
			return entry, err
		})
		if err != nil {
			return ProjectConfigurationAuditPage{}, err
		}
		page := ProjectConfigurationAuditPage{Items: items}
		if len(items) > query.Limit {
			page.Items = items[:query.Limit]
			last := page.Items[query.Limit-1]
			raw, err := json.Marshal(spaceAuditPosition{Scope: scope, At: &last.OccurredAt, ID: last.ID})
			if err != nil {
				return ProjectConfigurationAuditPage{}, err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		return page, nil
	})
}

func (s *Service) ProjectConfigurationAuditEvent(ctx context.Context, actor Actor, projectID, eventID string) (ProjectConfigurationAuditDetail, error) {
	if actor.IsApplication() {
		return ProjectConfigurationAuditDetail{}, applicationOperationForbidden()
	}
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (ProjectConfigurationAuditDetail, error) {
		scope, err := projectAuthorizationContext(tx, actor, projectID, "configuration_audit.read_project")
		if err != nil {
			return ProjectConfigurationAuditDetail{}, err
		}
		if _, err := requireConfigAdmin(ctx, scope.Transaction(), actor, scope.ProjectID(), false); err != nil {
			return ProjectConfigurationAuditDetail{}, err
		}
		if !configIdentifier.MatchString(eventID) {
			return ProjectConfigurationAuditDetail{}, projectConfigurationAuditEventMissing()
		}
		var detail ProjectConfigurationAuditDetail
		var raw []byte
		row := tx.QueryRowContext(ctx, `SELECT `+projectConfigurationAuditColumns+`,
			CASE WHEN jsonb_typeof(event.details)='object' THEN event.details ELSE '{}'::jsonb END`+projectConfigurationAuditFrom+`
			WHERE (event.tenant_id,event.project_id,event.id)=($1,$2,$3) AND `+projectConfigurationAuditAllowlist,
			actor.TenantID(), projectID, eventID)
		if err := scanProjectConfigurationAuditEntry(row, &detail.ProjectConfigurationAuditEntry, &raw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ProjectConfigurationAuditDetail{}, projectConfigurationAuditEventMissing()
			}
			return ProjectConfigurationAuditDetail{}, err
		}
		detail.Details, err = projectProjectConfigurationAuditDetails(detail.Type, raw)
		if err != nil {
			return ProjectConfigurationAuditDetail{}, err
		}
		return detail, nil
	})
}

func normalizeProjectConfigurationAuditQuery(query ProjectConfigurationAuditQuery) (ProjectConfigurationAuditQuery, error) {
	normalized, err := definitioncontract.NormalizeSpaceAuditQuery(query)
	var domain *Error
	if errors.As(err, &domain) {
		switch domain.Code {
		case "invalid_space_audit_filter":
			return ProjectConfigurationAuditQuery{}, invalid("invalid_project_configuration_audit_filter", domain.Message)
		case "invalid_space_audit_time_range":
			return ProjectConfigurationAuditQuery{}, invalid("invalid_project_configuration_audit_time_range", domain.Message)
		}
	}
	return normalized, err
}

func projectConfigurationAuditEventMissing() error {
	return missing("project_configuration_audit_event_not_found", "项目配置操作日志不存在或无法访问")
}

func projectConfigurationAuditCursorScope(actor Actor, projectID string, query ProjectConfigurationAuditQuery) string {
	// Share normalized filters with space audit while keeping both cursor domains distinct.
	filterScope := definitioncontract.SpaceAuditCursorScope(actor.TenantID(), projectID, actor.MemberID(), query)
	digest := sha256.Sum256([]byte("project_configuration_audit\x00" + filterScope))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

const projectConfigurationAuditAllowlist = `project_configuration_audit_allows(event.event_type,event.resource_type)`

// A captured template has its own audience. Use the source project as the audit
// resource without exposing the template ID to other project members.
const projectConfigurationAuditTemplateCapture = `event.event_type = 'project.template_created'`

const projectConfigurationAuditProjectResource = `event.resource_type IN ('project','project_lifecycle','project_config','project_definition_draft',
	'project_role_default_bindings','project_cross_space_field_bindings')`

const projectConfigurationAuditColumns = `event.id,event.event_type,event.occurred_at,
	CASE WHEN event.actor_member_id IS NOT NULL THEN 'member' ELSE 'system' END,
	COALESCE(member.id,''),COALESCE(member.name,actor_user.nickname, actor_user.name,''),
	CASE WHEN ` + projectConfigurationAuditTemplateCapture + ` THEN 'project' ELSE event.resource_type END,
	CASE WHEN ` + projectConfigurationAuditTemplateCapture + ` OR ` + projectConfigurationAuditProjectResource + `
		THEN event.project_id ELSE event.resource_id END,
	COALESCE(CASE WHEN NOT (` + projectConfigurationAuditTemplateCapture + `) THEN event.resource_revision END,0)`

const projectConfigurationAuditFrom = ` FROM audit_events event
	LEFT JOIN tenant_members member ON (member.tenant_id,member.id)=(event.tenant_id,event.actor_member_id)
	LEFT JOIN users actor_user ON actor_user.id=member.user_id`

const projectConfigurationAuditListSQL = `SELECT ` + projectConfigurationAuditColumns + projectConfigurationAuditFrom + `
	WHERE (event.tenant_id,event.project_id)=($1,$2) AND ` + projectConfigurationAuditAllowlist + `
		AND ($3::text='' OR event.event_type=$3)
		AND ($4::text='' OR event.actor_member_id=$4)
		AND ($5::timestamptz IS NULL OR event.occurred_at>=$5)
		AND ($6::timestamptz IS NULL OR event.occurred_at<$6)
		AND ($7::timestamptz IS NULL OR (event.occurred_at,event.id)<($7,$8))
	ORDER BY event.occurred_at DESC,event.id DESC LIMIT $9`

func scanProjectConfigurationAuditEntry(row scanner, entry *ProjectConfigurationAuditEntry, extra ...any) error {
	fields := []any{&entry.ID, &entry.Type, &entry.OccurredAt, &entry.Actor.Kind, &entry.Actor.MemberID, &entry.Actor.Name,
		&entry.Resource.Type, &entry.Resource.ID, &entry.Resource.Revision}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return err
	}
	entry.OccurredAt = entry.OccurredAt.UTC()
	return nil
}
