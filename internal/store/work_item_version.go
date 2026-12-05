package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"

	"ones.local/backend/internal/authzsql"
)

// WorkItemRevision compares the current work item facts the caller can read.
// The locked database row revision remains a separate internal precondition.
type WorkItemRevision string

func (revision WorkItemRevision) Valid() bool {
	text := string(revision)
	decoded, err := hex.DecodeString(text)
	return err == nil && len(decoded) == sha256.Size && hex.EncodeToString(decoded) == text
}

type workItemRevisionFacts struct {
	projectID, recordID string
	headerGeneration    int64
	fields              json.RawMessage
	assigneeGeneration  int64
	roles               json.RawMessage
}

func (facts workItemRevisionFacts) revision(access recordAccess) (WorkItemRevision, error) {
	encoded, err := json.Marshal(struct {
		Domain, TenantID, ProjectID, RecordID, MemberID, AppID, InstallationID string
		HeaderGeneration                                                       int64
		AssigneeGeneration                                                     int64
		Fields, Roles                                                          json.RawMessage
	}{
		Domain:   "work-item-mutation-v1",
		TenantID: access.actor.TenantID, ProjectID: access.projectID, RecordID: facts.recordID,
		MemberID: access.memberID(), AppID: access.actor.AppID, InstallationID: access.actor.InstallationID,
		HeaderGeneration: facts.headerGeneration, Fields: facts.fields, AssigneeGeneration: facts.assigneeGeneration, Roles: facts.roles,
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return WorkItemRevision(hex.EncodeToString(digest[:])), nil
}

type workItemRevisionKey struct {
	projectID string
	recordID  string
}

type workItemRevisionTarget struct {
	workItemRevisionKey
	admin bool
}

func (access recordAccess) loadWorkItemRevisions(ctx context.Context, ids []string, lifecycle authzsql.Lifecycle) (map[string]WorkItemRevision, error) {
	targets := make([]workItemRevisionTarget, 0, len(ids))
	for _, id := range ids {
		targets = append(targets, workItemRevisionTarget{workItemRevisionKey{access.projectID, id}, access.admin})
	}
	scoped, err := loadWorkItemRevisionScope(ctx, access.tx, access.actor, targets, lifecycle)
	if err != nil {
		return nil, err
	}
	revisions := make(map[string]WorkItemRevision, len(scoped))
	for key, revision := range scoped {
		revisions[key.recordID] = revision
	}
	return revisions, nil
}

// Only ids in the already authorized page are collected. The current field
// policies run in a single indexed read even for several projects.
func loadWorkItemRevisionScope(ctx context.Context, tx *sql.Tx, actor Principal, targets []workItemRevisionTarget,
	lifecycle authzsql.Lifecycle) (map[workItemRevisionKey]WorkItemRevision, error) {
	revisions := make(map[workItemRevisionKey]WorkItemRevision, len(targets))
	if len(targets) == 0 {
		return revisions, nil
	}
	projects, ids, admins := make([]string, 0, len(targets)), make([]string, 0, len(targets)), make([]bool, 0, len(targets))
	for _, target := range targets {
		projects, ids, admins = append(projects, target.projectID), append(ids, target.recordID), append(admins, target.admin)
	}
	member := actor.MemberID
	if actor.IsApplication() {
		member = ""
	}
	rows, err := queryRows(ctx, tx, func(row scanner) (workItemRevisionFacts, error) {
		var facts workItemRevisionFacts
		err := row.Scan(&facts.projectID, &facts.recordID, &facts.headerGeneration, &facts.fields, &facts.assigneeGeneration, &facts.roles)
		return facts, err
	}, `SELECT r.project_id, r.id, r.record_header_generation,
		COALESCE((SELECT jsonb_agg(jsonb_build_array(field.id, COALESCE(clock.generation,0)) ORDER BY field.id COLLATE "C")
			FROM field_defs field
			LEFT JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id,clock.field_id)
				=(r.tenant_id,r.project_id,r.id,field.id)
			WHERE (field.tenant_id,field.project_id,field.type_id)=(r.tenant_id,r.project_id,r.type_id)
				AND field.kind<>'formula' AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(5), authzsql.Ref("target.admin"))+`), '[]'::jsonb),
		CASE WHEN $5::text<>'' THEN COALESCE(assignee_clock.generation,0) ELSE 0 END,
		CASE WHEN $5::text<>'' THEN COALESCE((
			SELECT jsonb_agg(jsonb_build_array(role.item->>'id',COALESCE(role_clock.generation,0)) ORDER BY (role.item->>'id') COLLATE "C")
			FROM jsonb_array_elements(COALESCE(NULLIF(pinned.snapshot->'roles','null'::jsonb),'[]'::jsonb)) AS role(item)
			LEFT JOIN record_assignment_clocks role_clock ON (role_clock.tenant_id,role_clock.project_id,role_clock.record_id,role_clock.role_id)
				=(r.tenant_id,r.project_id,r.id,role.item->>'id')
			WHERE NOT (COALESCE(r.inactive_role_ids,'[]'::jsonb) ? (role.item->>'id'))
		), '[]'::jsonb) ELSE '[]'::jsonb END
		FROM unnest($2::text[],$3::uuid[],$4::boolean[]) AS target(project_id,id,admin)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,target.project_id,target.id)
		JOIN project_record_flows pinned ON (pinned.tenant_id,pinned.project_id,pinned.config_revision,pinned.type_id,pinned.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		LEFT JOIN record_assignment_clocks assignee_clock ON (assignee_clock.tenant_id,assignee_clock.project_id,assignee_clock.record_id,assignee_clock.role_id)
			=(r.tenant_id,r.project_id,r.id,'')
		WHERE `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("target.admin"), lifecycle),
		actor.TenantID, projects, ids, admins, member)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		revision, err := row.revision(recordAccess{actor: actor, projectID: row.projectID})
		if err != nil {
			return nil, err
		}
		revisions[workItemRevisionKey{row.projectID, row.recordID}] = revision
	}
	return revisions, nil
}

func (access recordAccess) workItemRevision(ctx context.Context, recordID string, lifecycle authzsql.Lifecycle) (WorkItemRevision, error) {
	revisions, err := access.loadWorkItemRevisions(ctx, []string{recordID}, lifecycle)
	if err != nil {
		return "", err
	}
	revision, available := revisions[recordID]
	if !available {
		return "", invisibleRecord()
	}
	return revision, nil
}

func (access recordAccess) requireWorkItemRevision(ctx context.Context, recordID string, expected WorkItemRevision) error {
	actual, err := access.workItemRevision(ctx, recordID, authzsql.Active)
	if err != nil {
		return err
	}
	if actual != expected {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	return nil
}

func (access recordAccess) workItemBatchRevisions(ctx context.Context, ids []string, lifecycle authzsql.Lifecycle) ([]WorkItemBatchItem, error) {
	revisions, err := access.loadWorkItemRevisions(ctx, ids, lifecycle)
	if err != nil {
		return nil, err
	}
	items := make([]WorkItemBatchItem, 0, len(ids))
	for _, id := range ids {
		revision, ok := revisions[id]
		if !ok {
			return nil, invisibleRecord()
		}
		items = append(items, WorkItemBatchItem{ID: id, Revision: revision})
	}
	return items, nil
}
