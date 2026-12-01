package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type CreateWorkItemTypeReuseInput struct {
	SourceProjectID  string            `json:"sourceProjectId,omitempty"`
	SourceTemplateID string            `json:"sourceTemplateId,omitempty"`
	SourceTypeID     string            `json:"sourceTypeId"`
	GroupMappings    map[string]string `json:"groupMappings,omitempty"`
}

type WorkItemTypeReuse struct {
	ID                    string     `json:"id"`
	TargetProjectID       string     `json:"targetProjectId"`
	TargetTypeID          string     `json:"targetTypeId,omitempty"`
	SourceSpaceID         string     `json:"sourceSpaceId"`
	SourceProjectID       string     `json:"sourceProjectId,omitempty"`
	SourceTemplateID      string     `json:"sourceTemplateId,omitempty"`
	SourceTypeID          string     `json:"sourceTypeId"`
	SourceRevision        int64      `json:"sourceRevision"`
	TargetProjectRevision int64      `json:"targetProjectRevision"`
	State                 string     `json:"state"`
	SyncStopped           bool       `json:"syncStopped"`
	IssueCode             string     `json:"issueCode,omitempty"`
	CreatedAt             time.Time  `json:"createdAt"`
	UpdatedAt             time.Time  `json:"updatedAt"`
	DetachedAt            *time.Time `json:"detachedAt,omitempty"`
}

type workItemTypeReuseState struct {
	WorkItemTypeReuse
	tenant, creator, sourceApprover string
	groupMappings                   map[string]string
	dueAt                           sql.NullTime
	consecutiveFailures             int
}

const workItemTypeReuseColumns = `tenant_id,id,target_project_id,COALESCE(target_type_id,''),source_space_id,
	COALESCE(source_project_id,''),COALESCE(source_template_id,''),source_type_id,source_revision,target_project_revision,
	state,COALESCE(last_issue_code,''),created_at,updated_at,detached_at,created_by_member_id,
	COALESCE(source_approved_by_member_id,''),group_mappings,next_attempt_at,consecutive_failures`

func scanWorkItemTypeReuse(row scanner) (workItemTypeReuseState, error) {
	var item workItemTypeReuseState
	var groups []byte
	err := row.Scan(&item.tenant, &item.ID, &item.TargetProjectID, &item.TargetTypeID,
		&item.SourceSpaceID, &item.SourceProjectID, &item.SourceTemplateID, &item.SourceTypeID,
		&item.SourceRevision, &item.TargetProjectRevision, &item.State, &item.IssueCode, &item.CreatedAt,
		&item.UpdatedAt, &item.DetachedAt, &item.creator, &item.sourceApprover, &groups, &item.dueAt, &item.consecutiveFailures)
	if err != nil {
		return item, err
	}
	item.SyncStopped = item.State == "blocked" && !item.dueAt.Valid
	item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
	if item.DetachedAt != nil {
		detachedAt := item.DetachedAt.UTC()
		item.DetachedAt = &detachedAt
	}
	return item, json.Unmarshal(groups, &item.groupMappings)
}

func readWorkItemTypeReuse(ctx context.Context, scope configScope, id string, write bool) (workItemTypeReuseState, error) {
	statement := `SELECT ` + workItemTypeReuseColumns + ` FROM work_item_type_reuses WHERE (tenant_id,target_project_id,id)=($1,$2,$3)`
	if write {
		statement += " FOR UPDATE"
	}
	item, err := scanWorkItemTypeReuse(scope.tx.QueryRowContext(ctx, statement, scope.args(id)...))
	if errors.Is(err, sql.ErrNoRows) {
		return item, missing("work_item_type_reuse_not_found", "复用工作项类型不存在或无法访问")
	}
	return item, err
}

func (s *Store) WorkItemTypeReuses(ctx context.Context, actor Principal, projectID string) ([]WorkItemTypeReuse, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, false); err != nil {
		return nil, err
	}
	rows, err := queryRows(ctx, tx, scanWorkItemTypeReuse, `SELECT `+workItemTypeReuseColumns+` FROM work_item_type_reuses
		WHERE (tenant_id,target_project_id)=($1,$2) ORDER BY created_at,id`, actor.TenantID, projectID)
	if err != nil {
		return nil, err
	}
	items := make([]WorkItemTypeReuse, 0, len(rows))
	for _, row := range rows {
		items = append(items, row.WorkItemTypeReuse)
	}
	return items, tx.Commit()
}

func normalizeWorkItemTypeReuseInput(input *CreateWorkItemTypeReuseInput) error {
	input.SourceProjectID, input.SourceTemplateID = strings.TrimSpace(input.SourceProjectID), strings.TrimSpace(input.SourceTemplateID)
	if (input.SourceProjectID == "") == (input.SourceTemplateID == "") || (input.SourceProjectID != "" && !configIdentifier.MatchString(input.SourceProjectID)) ||
		(input.SourceTemplateID != "" && !configIdentifier.MatchString(input.SourceTemplateID)) || !configIdentifier.MatchString(input.SourceTypeID) || len(input.GroupMappings) > 128 {
		return invalid("invalid_work_item_type_reuse", "请选择一个有效的来源项目或模板及其工作项类型")
	}
	for from, to := range input.GroupMappings {
		if !configIdentifier.MatchString(from) || !configIdentifier.MatchString(to) {
			return invalid("invalid_work_item_type_reuse", "权限组映射标识无效")
		}
	}
	return nil
}

func (s *Store) CreateWorkItemTypeReuse(ctx context.Context, actor Principal, projectID string, input CreateWorkItemTypeReuseInput) (WorkItemTypeReuse, error) {
	if actor.IsApplication() {
		return WorkItemTypeReuse{}, applicationOperationForbidden()
	}
	if err := normalizeWorkItemTypeReuseInput(&input); err != nil {
		return WorkItemTypeReuse{}, err
	}
	if input.SourceProjectID == projectID {
		return WorkItemTypeReuse{}, invalid("invalid_work_item_type_reuse", "来源项目须与目标项目不同")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, true); err != nil {
		return WorkItemTypeReuse{}, err
	}
	if _, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, true); err != nil {
		return WorkItemTypeReuse{}, err
	}
	scope := configScope{tx: tx, tenant: actor.TenantID, project: projectID}
	var targetSpace string
	if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id,id)=($1,$2)`, scope.args()...).Scan(&targetSpace); err != nil {
		return WorkItemTypeReuse{}, err
	}
	request := workItemTypeReuseState{tenant: actor.TenantID, creator: actor.MemberID, groupMappings: input.GroupMappings,
		WorkItemTypeReuse: WorkItemTypeReuse{TargetProjectID: projectID, SourceProjectID: input.SourceProjectID,
			SourceTemplateID: input.SourceTemplateID, SourceTypeID: input.SourceTypeID}}
	sourceSpace, _, source, err := loadWorkItemTypeReuseSource(ctx, tx, actor, request)
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	if err := scope.checkWorkItemTypeReuseCycle(ctx, input.SourceProjectID, source.Types); err != nil {
		return WorkItemTypeReuse{}, err
	}
	state := "active"
	if sourceSpace != targetSpace {
		if _, err := requireSpaceAdmin(ctx, tx, actor, targetSpace, false); err != nil {
			return WorkItemTypeReuse{}, err
		}
		state = "pending"
	}
	id, err := newSystemID()
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	if input.GroupMappings == nil {
		input.GroupMappings = map[string]string{}
	}
	groups, err := json.Marshal(input.GroupMappings)
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	item, err := scanWorkItemTypeReuse(tx.QueryRowContext(ctx, `INSERT INTO work_item_type_reuses
		(tenant_id,target_project_id,id,source_project_id,source_template_id,source_space_id,source_type_id,created_by_member_id,group_mappings,state)
		VALUES ($1,$2,$3,NULLIF($4,''),NULLIF($5,''),$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING RETURNING `+workItemTypeReuseColumns,
		scope.args(id, input.SourceProjectID, input.SourceTemplateID, sourceSpace, input.SourceTypeID, actor.MemberID, string(groups), state)...))
	if errors.Is(err, sql.ErrNoRows) {
		return WorkItemTypeReuse{}, conflict("work_item_type_reuse_exists", "项目已经存在该类型的复用关系")
	}
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	if err := appendWorkItemTypeReuseEvent(ctx, scope, actor, "project.type_reuse_created", item); err != nil {
		return WorkItemTypeReuse{}, err
	}
	return item.WorkItemTypeReuse, tx.Commit()
}

func appendWorkItemTypeReuseEvent(ctx context.Context, scope configScope, actor Principal, event string, item workItemTypeReuseState) error {
	return appendEvent(ctx, scope.tx, actor, scope.project, event,
		eventResource{Type: "work_item_type_reuse", ID: item.ID, Revision: item.TargetProjectRevision},
		map[string]any{"reuseId": item.ID, "sourceTypeId": item.SourceTypeID, "targetTypeId": item.TargetTypeID,
			"sourceRevision": item.SourceRevision, "state": item.State, "issueCode": item.IssueCode})
}

func (scope configScope) checkWorkItemTypeReuseCycle(ctx context.Context, sourceProjectID string, sourceTypes []ProjectWorkItemType) error {
	if sourceProjectID == "" {
		return nil
	}
	ids := make([]string, 0, len(sourceTypes))
	for _, kind := range sourceTypes {
		ids = append(ids, kind.ID)
	}
	return scope.requireNoMatch(ctx, "work_item_type_reuse_cycle", "项目类型复用不能构成循环", `WITH RECURSIVE sources(project_id,type_id) AS (
		SELECT $3::text,unnest($4::text[]) UNION
		SELECT reuse.source_project_id,component.source_id FROM sources s
		JOIN work_item_type_reuse_components component ON (component.tenant_id,component.target_project_id,component.kind,component.local_id)
			=($1,s.project_id,'type',s.type_id) AND component.claimed
		JOIN work_item_type_reuses reuse ON (reuse.tenant_id,reuse.target_project_id,reuse.id)
			=(component.tenant_id,component.target_project_id,component.reuse_id)
		WHERE reuse.state<>'detached' AND reuse.source_project_id IS NOT NULL
	) SELECT EXISTS(SELECT 1 FROM sources WHERE project_id=$2)`, sourceProjectID, ids)
}
