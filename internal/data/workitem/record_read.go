package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	"github.com/AsterLabsHQ/aster-server/internal/data/statussql"
)

const projectRowColumns = authzsql.ProjectRowColumns

type projectRow struct {
	project          definitionmodel.Project
	templateID       sql.NullString
	templateRevision sql.NullInt64
}

func (row *projectRow) targets() []any {
	return []any{&row.project.ID, &row.project.Name, &row.project.SpaceID, &row.templateID, &row.templateRevision, &row.project.LifecycleRevision}
}

func (row *projectRow) value() definitionmodel.Project {
	result := row.project
	result.TemplateID, result.TemplateRevision = row.templateID.String, row.templateRevision.Int64
	return result
}

func projectRoleAccessWithProject(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) (definitionmodel.Project, int64, string, error) {
	if actor.IsApplication() {
		return definitionmodel.Project{}, 0, "", applicationOperationForbidden()
	}
	if actor.Kind() != authz.Member {
		return definitionmodel.Project{}, 0, "", missing("project_not_found", "项目不存在或无法访问")
	}
	return authzread.ProjectRoleAccessWithProject(ctx, tx, actor.Subject, projectID, false)
}

const recordHasNewWorkflowVersionSQL = `EXISTS (
	SELECT 1 FROM projects workflow_project
	JOIN project_record_flows workflow_pinned ON
		(workflow_pinned.tenant_id, workflow_pinned.project_id, workflow_pinned.config_revision, workflow_pinned.type_id, workflow_pinned.flow_key) =
		(r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
	LEFT JOIN project_record_flows workflow_available ON
		(workflow_available.tenant_id, workflow_available.project_id, workflow_available.config_revision, workflow_available.type_id, workflow_available.flow_key) =
		(r.tenant_id, r.project_id, COALESCE((SELECT revision FROM project_config_revisions
			WHERE (tenant_id, project_id) = (r.tenant_id, r.project_id)
			AND revision <= workflow_project.current_config_revision AND (revision = 1 OR definition_draft_revision IS NOT NULL)
			ORDER BY revision DESC LIMIT 1), 0), r.type_id, r.flow_key)
	WHERE (workflow_project.tenant_id, workflow_project.id) = (r.tenant_id, r.project_id)
		AND workflow_available.snapshot IS DISTINCT FROM workflow_pinned.snapshot
)`

type recordFlowSnapshot = workitemmodel.RecordFlowSnapshot

func activeRecordRoles(roles []configmodel.ProjectRoleDefinition, inactive []string) []configmodel.ProjectRoleDefinition {
	return workitemmodel.ActiveRecordRoles(roles, inactive)
}

const recordColumns = `r.id, r.type_id, r.title, r.status, r.attributes, r.revision, COALESCE(t.owner_id::text, ''),
	COALESCE((SELECT jsonb_agg(a.member_id ORDER BY a.member_id) FROM record_assignees a
		WHERE (a.tenant_id, a.project_id, a.record_id) = (r.tenant_id, r.project_id, r.id)), '[]'::jsonb),
	COALESCE(to_char(r.planned_start_date, 'YYYY-MM-DD'), ''),
	COALESCE(to_char(r.planned_due_date, 'YYYY-MM-DD'), ''),
	r.estimate_minutes,
	COALESCE((SELECT jsonb_agg(d.predecessor_id ORDER BY d.predecessor_id) FROM task_dependencies d
		WHERE (d.tenant_id, d.project_id, d.task_id) = (r.tenant_id, r.project_id, r.id)), '[]'::jsonb), r.archived_at,
	r.flow_key, flow.snapshot,
	(SELECT jsonb_object_agg(roles.role_id, roles.member_ids) FROM (
		SELECT a.role_id, jsonb_agg(a.member_id ORDER BY a.member_id) AS member_ids FROM record_role_assignments a
		WHERE (a.tenant_id, a.project_id, a.record_id) = (r.tenant_id, r.project_id, r.id) GROUP BY a.role_id
	) roles), COALESCE(r.business_line_id, ''), r.inactive_role_ids, r.recovered_revision, ` + recordDisplayCodeSQL + ", " + recordHasNewWorkflowVersionSQL + `,
	r.terminated_at, COALESCE(r.terminated_by_member_id, ''), COALESCE(r.termination_reason_id, ''), COALESCE(r.termination_note, ''),
	r.frozen_at, COALESCE(r.frozen_by_member_id, ''), COALESCE(r.freeze_note, '')`

const recordFrom = ` FROM records r
	LEFT JOIN tasks t ON (t.tenant_id, t.project_id, t.id) = (r.tenant_id, r.project_id, r.id)
	JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)`

const recordQuery = `SELECT ` + recordColumns + recordFrom

func scanFullRecord(row scanner) (workitembiz.Record, error) {
	return scanFullRecordWithPrefix(row)
}

func scanFullRecordWithPrefix(row scanner, prefix ...any) (workitembiz.Record, error) {
	return scanRecordFlow(row, nil, prefix...)
}

func scanRecordFlow(row scanner, flows map[string]recordFlowSnapshot, prefix ...any) (workitembiz.Record, error) {
	var result workitembiz.Record
	var values, assignees, predecessors, flow, roles, inactiveRoleIDs []byte
	var schedule Schedule
	var minutes sql.NullInt32
	var recoveredRevision int64
	var terminatedAt, frozenAt *time.Time
	var terminatedBy, terminationReason, terminationNote, frozenBy, freezeNote string
	if err := row.Scan(append(prefix, &result.ID, &result.TypeID, &result.Title, &result.Status, &values, &result.Revision,
		&result.OwnerID, &assignees, &schedule.StartDate, &schedule.DueDate, &minutes, &predecessors, &result.ArchivedAt,
		&result.WorkflowID, &flow,
		&roles, &result.BusinessLineID, &inactiveRoleIDs, &recoveredRevision,
		&result.DisplayCode, &result.HasNewWorkflowVersion,
		&terminatedAt, &terminatedBy, &terminationReason, &terminationNote,
		&frozenAt, &frozenBy, &freezeNote)...); err != nil {
		return workitembiz.Record{}, err
	}
	result.SetRecoveredRevision(recoveredRevision)
	if result.ArchivedAt != nil {
		archivedAt := result.ArchivedAt.UTC()
		result.ArchivedAt = &archivedAt
	}
	if terminatedAt != nil {
		at := terminatedAt.UTC()
		result.Termination = &workitembiz.RecordTermination{
			At:       at,
			MemberID: terminatedBy,
			ReasonID: terminationReason,
			Note:     terminationNote,
		}
	}
	if frozenAt != nil {
		at := frozenAt.UTC()
		result.Freeze = &workitembiz.RecordFreeze{
			At:       at,
			MemberID: frozenBy,
			Note:     freezeNote,
		}
	}
	if err := json.Unmarshal(values, &result.Values); err != nil {
		return workitembiz.Record{}, err
	}
	if err := json.Unmarshal(assignees, &result.AssigneeIDs); err != nil {
		return workitembiz.Record{}, err
	}
	if err := json.Unmarshal(predecessors, &result.PredecessorIDs); err != nil {
		return workitembiz.Record{}, err
	}
	if minutes.Valid {
		value := int(minutes.Int32)
		schedule.EstimateMinutes = &value
	}
	if schedule.StartDate != "" || schedule.DueDate != "" || schedule.EstimateMinutes != nil {
		result.Schedule = &schedule
	}
	if len(roles) > 0 {
		if err := json.Unmarshal(roles, &result.RoleAssignments); err != nil {
			return workitembiz.Record{}, err
		}
	}
	if len(inactiveRoleIDs) > 0 {
		var inactive []string
		if err := json.Unmarshal(inactiveRoleIDs, &inactive); err != nil {
			return workitembiz.Record{}, err
		}
		result.SetInactiveRoleIDs(inactive)
	}
	var snapshot recordFlowSnapshot
	if err := json.Unmarshal(flow, &snapshot); err != nil {
		return workitembiz.Record{}, err
	}
	snapshot.Apply(&result, result.WorkflowID)
	if flows != nil && snapshot.NodeFlow != nil {
		flows[result.ID] = snapshot
	}
	return result, nil
}

func findFullRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (workitembiz.Record, error) {
	return lookupFullRecord(ctx, tx, tenantID, projectID, recordID, false)
}

func requireRecordMutable(record workitembiz.Record) error {
	return workitemmodel.RequireRecordMutable(record.Termination != nil, record.Freeze != nil)
}

func findFullRecordIncludingArchived(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (workitembiz.Record, error) {
	return lookupFullRecord(ctx, tx, tenantID, projectID, recordID, true)
}

func lookupFullRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, includeArchived bool) (workitembiz.Record, error) {
	if !workitembiz.ValidWorkItemID(recordID) {
		return workitembiz.Record{}, invisibleRecord()
	}
	var row *sql.Row
	if includeArchived {
		row = tx.QueryRowContext(ctx, recordQuery+` WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+
			authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.NotDeleted), tenantID, projectID, recordID)
	} else {
		row = tx.QueryRowContext(ctx, recordQuery+` WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND `+
			authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active), tenantID, projectID, recordID)
	}
	result, err := scanFullRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.Record{}, invisibleRecord()
	}
	return result, err
}

func defaultWorkflow() *configmodel.Workflow {
	return &configmodel.Workflow{
		InitialStatusID: "todo",
		Statuses: []configmodel.WorkflowStatus{
			{ID: "todo", Name: "待开始", Category: "todo"},
			{ID: "in_progress", Name: "进行中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"},
		},
		Transitions: []configmodel.WorkflowTransition{
			{From: "todo", To: "in_progress"},
			{From: "in_progress", To: "todo"},
			{From: "in_progress", To: "done"},
			{From: "done", To: "in_progress"},
		},
	}
}

func decodeWorkflow(raw []byte) (*configmodel.Workflow, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return defaultWorkflow(), nil
	}
	var result configmodel.Workflow
	return &result, json.Unmarshal(raw, &result)
}

const projectTypeColumns = `t.id, t.key, t.name, t.is_task, t.disabled, t.work_time_tracking, t.workflow, COALESCE(NULLIF(t.visibility, 'project'), ''),
		t.action_policy, to_jsonb(t.read_group_ids), t.visibility_rules, t.overall_schedule, COALESCE((
		SELECT jsonb_agg(jsonb_build_object('id', f.id, 'key', f.key, 'name', f.name, 'kind', f.kind,
			'required', f.required, 'helpText', f.help_text, 'helpLinks', f.help_links,
			'children', f.compound_children, 'compoundLayout', f.compound_layout, 'formula', f.formula, 'numberFormat', f.number_format,
			'readRoleIds', NULLIF(f.read_role_ids, '{}'::text[]),
			'writeRoleIds', NULLIF(f.write_role_ids, '{}'::text[]), 'readGroupIds', NULLIF(f.read_group_ids, '{}'::text[]),
			'writeGroupIds', NULLIF(f.write_group_ids, '{}'::text[]), 'options', COALESCE((SELECT jsonb_agg(jsonb_build_object('id', o.id, 'label', o.label, 'color', o.color, 'disabled', o.disabled, 'parentId', o.parent_id)
				ORDER BY o.position, o.id) FROM field_options o WHERE
				(o.tenant_id, o.project_id, o.type_id, o.field_id) = (f.tenant_id, f.project_id, f.type_id, f.id)
			), '[]'::jsonb)) ORDER BY f.position, f.id)
		FROM field_defs f WHERE (f.tenant_id, f.project_id, f.type_id) = (t.tenant_id, t.project_id, t.id)
	), '[]'::jsonb)`

const projectTypesQuery = `SELECT ` + projectTypeColumns + ` FROM entity_types t WHERE t.tenant_id = $1 AND t.project_id = $2`

func loadProjectTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]configmodel.Type, error) {
	rows, err := tx.QueryContext(ctx, projectTypesQuery+` ORDER BY position, id`, tenantID, projectID)
	return scanRows(rows, err, scanType)
}

func scanType(row scanner) (configmodel.Type, error) {
	var result configmodel.Type
	var fields, workflow, policy, readGroups, visibilityRules, overallSchedule []byte
	err := row.Scan(&result.ID, &result.Key, &result.Name, &result.IsTask, &result.Disabled, &result.WorkTimeTracking,
		&workflow, &result.Visibility, &policy, &readGroups, &visibilityRules, &overallSchedule, &fields)
	if err == nil {
		err = json.Unmarshal(fields, &result.Fields)
	}
	if err == nil {
		result.Workflow, err = decodeWorkflow(workflow)
	}
	if err == nil && len(policy) != 0 {
		err = json.Unmarshal(policy, &result.ActionPolicy)
	}
	if err == nil && len(overallSchedule) != 0 {
		err = json.Unmarshal(overallSchedule, &result.OverallSchedule)
	}
	if err == nil {
		err = json.Unmarshal(readGroups, &result.ReadGroupIDs)
		if len(result.ReadGroupIDs) == 0 {
			result.ReadGroupIDs = nil
		}
	}
	if err == nil {
		err = json.Unmarshal(visibilityRules, &result.VisibilityRules)
		if len(result.VisibilityRules) == 0 {
			result.VisibilityRules = nil
		}
	}
	return result, err
}

type recordHierarchySummary struct {
	parent     *RecordHierarchyParent
	childCount int64
}

type recordHierarchyScope struct {
	projectID string
	recordID  string
	admin     bool
}

func (access recordAccess) hierarchyScope(recordID string) recordHierarchyScope {
	return recordHierarchyScope{projectID: access.projectID, recordID: recordID, admin: access.admin}
}

const (
	recordHierarchyParentSeekSQL = `LATERAL (SELECT candidate.* FROM records candidate
		WHERE (candidate.tenant_id,candidate.project_id,candidate.id) >= (link.tenant_id,link.project_id,link.source_id)
		ORDER BY candidate.tenant_id,candidate.project_id,candidate.id LIMIT 1) r`
	recordHierarchyChildSeekSQL = `LATERAL (SELECT candidate.* FROM records candidate
		WHERE (candidate.tenant_id,candidate.project_id,candidate.id) >= (link.tenant_id,link.project_id,link.target_id)
		ORDER BY candidate.tenant_id,candidate.project_id,candidate.id LIMIT 1) r`
)

func loadRecordHierarchySummaries(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, scopes []recordHierarchyScope) ([]recordHierarchySummary, error) {
	if len(scopes) == 0 {
		return nil, nil
	}
	projects, ids, admins := make([]string, len(scopes)), make([]string, len(scopes)), make([]bool, len(scopes))
	for i, scope := range scopes {
		projects[i], ids[i], admins[i] = scope.projectID, scope.recordID, scope.admin
	}
	memberID := actor.MemberID()
	if actor.IsApplication() {
		memberID = ""
	}
	rows, err := tx.QueryContext(ctx, `SELECT COALESCE(parent.id::text, ''),
		COALESCE(parent.title, ''), COALESCE(parent.relation_id, ''), children.count
		FROM unnest($2::text[], $3::uuid[], $4::boolean[]) WITH ORDINALITY AS requested(project_id, id, admin, position)
		LEFT JOIN LATERAL (
			SELECT r.id, r.title, link.relation_id
			FROM LATERAL (
				SELECT inbound.tenant_id,inbound.project_id,inbound.target_id,inbound.source_id,inbound.relation_id
				FROM record_links inbound WHERE inbound.hierarchy
					AND (inbound.tenant_id,inbound.project_id,inbound.target_id)>=($1,requested.project_id,requested.id)
				ORDER BY inbound.tenant_id,inbound.project_id,inbound.target_id LIMIT 1
			) link
			JOIN `+recordHierarchyParentSeekSQL+`
				ON (r.tenant_id, r.project_id, r.id) = (link.tenant_id, link.project_id, link.source_id)
			WHERE (link.tenant_id, link.project_id, link.target_id) = ($1, requested.project_id, requested.id)
				AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("requested.admin"), authzsql.Active)+`
		) parent ON true
		CROSS JOIN LATERAL (
			SELECT count(*) FROM record_links link
			JOIN `+recordHierarchyChildSeekSQL+`
				ON (r.tenant_id, r.project_id, r.id) = (link.tenant_id, link.project_id, link.target_id)
			WHERE (link.tenant_id, link.project_id, link.source_id) = ($1, requested.project_id, requested.id)
				AND link.hierarchy AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("requested.admin"), authzsql.Active)+`
		) children
		ORDER BY requested.position`, actor.TenantID(), projects, ids, admins, memberID)
	return scanRows(rows, err, func(row scanner) (recordHierarchySummary, error) {
		var parent RecordHierarchyParent
		var summary recordHierarchySummary
		err := row.Scan(&parent.ID, &parent.Title, &parent.RelationID, &summary.childCount)
		if parent.ID != "" {
			summary.parent = &parent
		}
		return summary, err
	})
}

// Record returns one work item visible to actor in projectID, projected
// with field permissions, computed formulas, hierarchy summary, and scoped revision.
// Members can also read archived items. Applications only see active ones.
func (s *Service) Record(ctx context.Context, actor workitembiz.Actor, projectID, recordID string) (workitembiz.Record, error) {
	var result workitembiz.Record
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
		if err != nil {
			return err
		}
		activeOnly := actor.IsApplication()
		if err := access.requireRecordVisibility(ctx, recordID, activeOnly); err != nil {
			return err
		}
		record, err := lookupFullRecord(ctx, tx, actor.TenantID(), projectID, recordID, !activeOnly)
		if err != nil {
			return err
		}
		record, err = access.projectRecord(ctx, record)
		if err != nil {
			return err
		}
		hierarchy, err := loadRecordHierarchySummaries(ctx, tx, actor, []recordHierarchyScope{access.hierarchyScope(record.ID)})
		if err != nil {
			return err
		}
		summary := hierarchy[0]
		record.Parent, record.ChildCount = summary.parent, &summary.childCount
		record.MovedFrom, record.MovedTo, err = loadRecordMoveReferencesTx(ctx, tx, actor, projectID, record.ID)
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT `+statussql.Color+`, COALESCE((
				SELECT sprint.id::text FROM record_links membership
				JOIN records sprint ON (sprint.tenant_id,sprint.project_id,sprint.id)=(membership.tenant_id,membership.project_id,
					CASE WHEN membership.source_id=r.id THEN membership.target_id ELSE membership.source_id END)
				JOIN projects project ON (project.tenant_id,project.id)=(sprint.tenant_id,sprint.project_id)
				JOIN project_config_revisions config ON (config.tenant_id,config.project_id,config.revision)=
					(project.tenant_id,project.id,project.current_config_revision)
				WHERE (membership.tenant_id,membership.project_id)=(r.tenant_id,r.project_id) AND (membership.source_id=r.id OR membership.target_id=r.id)
				AND EXISTS (SELECT 1 FROM jsonb_array_elements(config.definition->'types') AS kind(def)
					WHERE kind.def->>'id'=sprint.type_id AND (kind.def#>'{sprint,itemRelationIds}') ? membership.relation_id)
				AND `+authzsql.RowVisible(authzsql.Table("sprint"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+` LIMIT 1), '')
			FROM records r WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`,
			actor.TenantID(), projectID, record.ID, access.memberID(), access.admin).Scan(&record.StatusColor, &record.SprintID); err != nil {
			return err
		}
		files := make(map[string][]workitembiz.RecordAttachment)
		if err := access.readAttachments(ctx, []string{record.ID}, recordReadLifecycle(activeOnly), files); err != nil {
			return err
		}
		record.Attachments = sliceOrEmpty(files[record.ID])
		record.WorkItemRevision, err = access.workItemRevision(ctx, record.ID, recordReadLifecycle(activeOnly))
		if err != nil {
			return err
		}
		result = record
		return nil
	})
	return result, err
}

type archivePosition struct {
	ArchivedAt *time.Time `json:"at"`
	ID         string     `json:"id"`
}

func readArchivePosition(cursor string) (archivePosition, error) {
	if cursor == "" {
		return archivePosition{}, nil
	}
	invalidCursor := invalid("invalid_cursor", "归档列表分页标识无效")
	var position archivePosition
	if !validate.DecodeCursor(cursor, 512, &position) || position.ArchivedAt == nil ||
		position.ArchivedAt.IsZero() || !workitembiz.ValidWorkItemID(position.ID) {
		return archivePosition{}, invalidCursor
	}
	return position, nil
}

// ArchivedRecords returns one cursor-paginated page of archived work items visible
// to actor in projectID.
func (s *Service) ArchivedRecords(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordPageQuery) (workitembiz.ArchivedRecordPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return workitembiz.ArchivedRecordPage{}, err
	}
	position, err := readArchivePosition(input.Cursor)
	if err != nil {
		return workitembiz.ArchivedRecordPage{}, err
	}
	var page workitembiz.ArchivedRecordPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		_, role, err := projectAccessWithRole(ctx, tx, actor, projectID, false)
		if err != nil {
			return err
		}
		access, err := loadRecordAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, recordQuery+`
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.archived_at IS NOT NULL
		  AND ($3::timestamptz IS NULL OR (r.archived_at, r.id) < ($3, $4)) AND `+
			authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Param(7), authzsql.NotDeleted)+` ORDER BY r.archived_at DESC, r.id DESC LIMIT $5`,
			actor.TenantID(), projectID, position.ArchivedAt, sql.NullString{String: position.ID, Valid: position.ID != ""},
			limit+1, actor.MemberID(), role == "admin")
		items, err := scanRows(rows, err, scanFullRecord)
		if err != nil {
			return err
		}
		page = workitembiz.ArchivedRecordPage{}
		if len(items) > limit {
			items = items[:limit]
			last := items[limit-1]
			raw, err := json.Marshal(archivePosition{ArchivedAt: last.ArchivedAt, ID: last.ID})
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		ids := make([]string, 0, len(items))
		for _, record := range items {
			ids = append(ids, record.ID)
		}
		revisions, err := access.loadWorkItemRevisions(ctx, ids, authzsql.NotDeleted)
		if err != nil {
			return err
		}
		archivers, err := loadRecordArchivers(ctx, tx, actor.TenantID(), projectID, ids)
		if err != nil {
			return err
		}
		if err := access.projectRecords(ctx, items); err != nil {
			return err
		}
		page.Items = make([]workitembiz.ArchivedRecord, 0, len(items))
		for _, record := range items {
			revision, ok := revisions[record.ID]
			if !ok {
				return invisibleRecord()
			}
			record.WorkItemRevision = revision
			page.Items = append(page.Items, workitembiz.ArchivedRecord{Record: record, ArchivedByMemberID: archivers[record.ID]})
		}
		return nil
	})
	return page, err
}

// loadRecordArchivers reads who archived each record from its last archive event.
func loadRecordArchivers(ctx context.Context, tx *sql.Tx, tenantID, projectID string, recordIDs []string) (map[string]string, error) {
	archivers := make(map[string]string, len(recordIDs))
	rows, err := tx.QueryContext(ctx, `SELECT item.id::text,event.actor_member_id
		FROM unnest($3::uuid[]) item(id)
		CROSS JOIN LATERAL (
			SELECT actor_member_id FROM audit_events
			WHERE (tenant_id,project_id,resource_id)=($1,$2,item.id::text)
				AND resource_type='work_item' AND event_type='work_item.archived'
			ORDER BY occurred_at DESC,id DESC LIMIT 1
		) event WHERE event.actor_member_id IS NOT NULL`, tenantID, projectID, recordIDs)
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var recordID, memberID string
		err := row.Scan(&recordID, &memberID)
		archivers[recordID] = memberID
		return struct{}{}, err
	})
	return archivers, err
}
