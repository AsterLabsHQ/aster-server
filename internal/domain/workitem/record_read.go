package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/definitionkit/configmodel"
)

const projectRowColumns = `p.id, p.name, p.space_id, p.template_id, p.template_revision, p.lifecycle_revision`

type projectRow struct {
	project          definitionkit.Project
	templateID       sql.NullString
	templateRevision sql.NullInt64
}

func (row *projectRow) targets() []any {
	return []any{&row.project.ID, &row.project.Name, &row.project.SpaceID, &row.templateID, &row.templateRevision, &row.project.LifecycleRevision}
}

func (row *projectRow) value() definitionkit.Project {
	result := row.project
	result.TemplateID, result.TemplateRevision = row.templateID.String, row.templateRevision.Int64
	return result
}

func projectRoleAccessWithProject(ctx context.Context, tx *sql.Tx, actor Actor, projectID string) (definitionkit.Project, int64, string, error) {
	if actor.IsApplication() {
		return definitionkit.Project{}, 0, "", applicationOperationForbidden()
	}
	if actor.Kind() != authz.Member {
		return definitionkit.Project{}, 0, "", missing("project_not_found", "项目不存在或无法访问")
	}
	var project projectRow
	var revision int64
	var role string
	err := tx.QueryRowContext(ctx, `SELECT `+projectRowColumns+`, COALESCE(p.current_config_revision, 0), m.role
		FROM projects p
		JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND p.id = $3 AND project_scope_is_active(p.tenant_id,p.id)
		AND m.member_id = $2 AND `+tenantMemberActiveSQL,
		actor.TenantID(), actor.MemberID(), projectID).
		Scan(append(project.targets(), &revision, &role)...)
	if errors.Is(err, sql.ErrNoRows) {
		return definitionkit.Project{}, 0, "", missing("project_not_found", "项目不存在或无法访问")
	}
	return project.value(), revision, role, err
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

type recordFlowSnapshot struct {
	InitialStatusID string                                       `json:"initialStatusId"`
	Statuses        []configmodel.WorkflowStatus                 `json:"statuses"`
	Transitions     []configmodel.ProjectWorkflowTransition      `json:"transitions"`
	Forms           map[string]*configmodel.RecordTransitionForm `json:"forms,omitempty"`
	Roles           []configmodel.ProjectRoleDefinition          `json:"roles,omitempty"`
	NodeFlow        *configmodel.ProjectNodeFlow                 `json:"nodeFlow,omitempty"`
}

func (flow recordFlowSnapshot) apply(record *Record, workflowID string) {
	record.WorkflowID = workflowID
	record.RoleDefinitions = activeRecordRoles(flow.Roles, record.InactiveRoleIDs())
	record.HasNodeFlow = flow.NodeFlow != nil
	record.Workflow = &configmodel.Workflow{
		InitialStatusID: flow.InitialStatusID, Statuses: flow.Statuses,
		Transitions: make([]configmodel.WorkflowTransition, 0, len(flow.Transitions)),
	}
	record.FlowTransitions = make([]configmodel.RecordFlowTransition, 0, len(flow.Transitions))
	for _, edge := range flow.Transitions {
		record.Workflow.Transitions = append(record.Workflow.Transitions, configmodel.WorkflowTransition{From: edge.From, To: edge.To})
		record.FlowTransitions = append(record.FlowTransitions, configmodel.RecordFlowTransition{
			From: edge.From, To: edge.To, RoleIDs: edge.RoleIDs, Form: flow.Forms[edge.FormID],
		})
	}
}

func activeRecordRoles(roles []configmodel.ProjectRoleDefinition, inactive []string) []configmodel.ProjectRoleDefinition {
	if len(inactive) > 0 {
		roles = slices.DeleteFunc(slices.Clone(roles), func(role configmodel.ProjectRoleDefinition) bool {
			return slices.Contains(inactive, role.ID)
		})
	}
	if len(roles) == 0 {
		return nil
	}
	return roles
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
	) roles), COALESCE(r.business_line_id, ''), r.inactive_role_ids, r.recovered_revision, ` + recordDisplayCodeSQL + ", " + recordHasNewWorkflowVersionSQL

const recordFrom = ` FROM records r
	LEFT JOIN tasks t ON (t.tenant_id, t.project_id, t.id) = (r.tenant_id, r.project_id, r.id)
	JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
		= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)`

const recordQuery = `SELECT ` + recordColumns + recordFrom

func scanFullRecord(row scanner) (Record, error) {
	return scanFullRecordWithPrefix(row)
}

func scanFullRecordWithPrefix(row scanner, prefix ...any) (Record, error) {
	var result Record
	var values, assignees, predecessors, flow, roles, inactiveRoleIDs []byte
	var schedule Schedule
	var minutes sql.NullInt32
	var recoveredRevision int64
	if err := row.Scan(append(prefix, &result.ID, &result.TypeID, &result.Title, &result.Status, &values, &result.Revision,
		&result.OwnerID, &assignees, &schedule.StartDate, &schedule.DueDate, &minutes, &predecessors, &result.ArchivedAt,
		&result.WorkflowID, &flow,
		&roles, &result.BusinessLineID, &inactiveRoleIDs, &recoveredRevision,
		&result.DisplayCode, &result.HasNewWorkflowVersion)...); err != nil {
		return Record{}, err
	}
	result.SetRecoveredRevision(recoveredRevision)
	if result.ArchivedAt != nil {
		archivedAt := result.ArchivedAt.UTC()
		result.ArchivedAt = &archivedAt
	}
	if err := json.Unmarshal(values, &result.Values); err != nil {
		return Record{}, err
	}
	if err := json.Unmarshal(assignees, &result.AssigneeIDs); err != nil {
		return Record{}, err
	}
	if err := json.Unmarshal(predecessors, &result.PredecessorIDs); err != nil {
		return Record{}, err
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
			return Record{}, err
		}
	}
	if len(inactiveRoleIDs) > 0 {
		var inactive []string
		if err := json.Unmarshal(inactiveRoleIDs, &inactive); err != nil {
			return Record{}, err
		}
		result.SetInactiveRoleIDs(inactive)
	}
	var snapshot recordFlowSnapshot
	if err := json.Unmarshal(flow, &snapshot); err != nil {
		return Record{}, err
	}
	snapshot.apply(&result, result.WorkflowID)
	return result, nil
}

func findFullRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (Record, error) {
	return lookupFullRecord(ctx, tx, tenantID, projectID, recordID, false)
}

func findFullRecordIncludingArchived(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (Record, error) {
	return lookupFullRecord(ctx, tx, tenantID, projectID, recordID, true)
}

func lookupFullRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, includeArchived bool) (Record, error) {
	if !ValidWorkItemID(recordID) {
		return Record{}, invisibleRecord()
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
		return Record{}, invisibleRecord()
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
			'children', f.compound_children, 'compoundLayout', f.compound_layout, 'formula', f.formula,
			'readRoleIds', NULLIF(f.read_role_ids, '{}'::text[]),
			'writeRoleIds', NULLIF(f.write_role_ids, '{}'::text[]), 'readGroupIds', NULLIF(f.read_group_ids, '{}'::text[]),
			'writeGroupIds', NULLIF(f.write_group_ids, '{}'::text[]), 'options', COALESCE((SELECT jsonb_agg(jsonb_build_object('id', o.id, 'label', o.label)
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

func scanMember(row scanner) (Member, error) {
	var item Member
	err := row.Scan(&item.ID, &item.Name)
	return item, err
}

func scanLink(row scanner) (Link, error) {
	var item Link
	err := row.Scan(&item.RelationID, &item.SourceID, &item.TargetID)
	return item, err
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

func loadRecordHierarchySummaries(ctx context.Context, tx *sql.Tx, actor Actor, scopes []recordHierarchyScope) ([]recordHierarchySummary, error) {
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

// Record returns one active work item visible to actor in projectID, projected
// with field permissions, computed formulas, hierarchy summary, and scoped revision.
func (s *Service) Record(ctx context.Context, actor Actor, projectID, recordID string) (Record, error) {
	var result Record
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, err := authorizeRecordRead(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		record, err := findFullRecord(ctx, tx, actor.TenantID(), projectID, recordID)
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
		record.WorkItemRevision, err = access.workItemRevision(ctx, record.ID, authzsql.Active)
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
	if len(cursor) > 512 {
		return archivePosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return archivePosition{}, invalidCursor
	}
	var position archivePosition
	if err := json.Unmarshal(raw, &position); err != nil || position.ArchivedAt == nil ||
		position.ArchivedAt.IsZero() || !ValidWorkItemID(position.ID) {
		return archivePosition{}, invalidCursor
	}
	return position, nil
}

// ArchivedRecords returns one cursor-paginated page of archived work items visible
// to actor in projectID.
func (s *Service) ArchivedRecords(ctx context.Context, actor Actor, projectID string, input RecordPageQuery) (ArchivedRecordPage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return ArchivedRecordPage{}, err
	}
	position, err := readArchivePosition(input.Cursor)
	if err != nil {
		return ArchivedRecordPage{}, err
	}
	var page ArchivedRecordPage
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
		page = ArchivedRecordPage{Items: items}
		if len(items) > limit {
			page.Items = items[:limit]
			last := page.Items[limit-1]
			raw, err := json.Marshal(archivePosition{ArchivedAt: last.ArchivedAt, ID: last.ID})
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		ids := make([]string, 0, len(page.Items))
		for _, record := range page.Items {
			ids = append(ids, record.ID)
		}
		revisions, err := access.loadWorkItemRevisions(ctx, ids, authzsql.NotDeleted)
		if err != nil {
			return err
		}
		for i, record := range page.Items {
			page.Items[i], err = access.projectRecord(ctx, record)
			if err != nil {
				return err
			}
			if revision, ok := revisions[record.ID]; ok {
				page.Items[i].WorkItemRevision = revision
			} else {
				return invisibleRecord()
			}
		}
		return nil
	})
	return page, err
}
