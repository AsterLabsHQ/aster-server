package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/reviewkit"
	"ones.local/backend/internal/searchkit"
	"ones.local/backend/internal/workitemkit"
	"slices"
)

type Store struct {
	crossSpaceHooks    crossspacekit.Hooks
	db                 *sql.DB
	notificationWriter notificationkit.Writer
	planningWriter     planningkit.Writer
	recordFlowWriter   definitionkit.ProjectRecordFlowWriter
	regionalHolidays   RegionalHolidayReader
	reviewWriter       reviewkit.Writer
	searchWriter       searchkit.Writer
	workItemWriter     workitemkit.Writer
}

type StoreOption func(*Store)

func New(db *sql.DB, options ...StoreOption) *Store {
	store := &Store{
		db:               db,
		planningWriter:   defaultTestPlanningWriter,
		recordFlowWriter: defaultTestProjectRecordFlowWriter,
		workItemWriter:   defaultTestWorkItemWriter,
	}
	for _, option := range options {
		option(store)
	}
	return store
}

func invalid(code, message string) error  { return &Error{Code: code, Message: message, Status: 400} }
func conflict(code, message string) error { return &Error{Code: code, Message: message, Status: 409} }
func missing(code, message string) error  { return &Error{Code: code, Message: message, Status: 404} }

const (
	recordDisplayCodeSQL  = workitemkit.RecordDisplayCodeSQL
	recordDeleteAction    = workitemkit.RecordDeleteAction
	recordRecoverAction   = workitemkit.RecordRecoverAction
	createRecordOperation = "create_record"
)

func normalizeTitle(title string) (string, error) { return workitemkit.NormalizeTitle(title) }
func normalizeAssignees(memberIDs []string) ([]string, error) {
	return workitemkit.NormalizeAssignees(memberIDs)
}

func projectAccess(ctx context.Context, tx *sql.Tx, principal Principal, projectID string, write bool) (Project, int64, error) {
	project, revision, _, err := projectAccessWithRole(ctx, tx, principal, projectID, write)
	return project, revision, err
}

func projectAccessWithRole(ctx context.Context, tx *sql.Tx, principal Principal, projectID string, write bool) (Project, int64, string, error) {
	project, revision, role, err := projectRoleAccess(ctx, tx, principal, projectID, write)
	if err == nil && write && role == "viewer" {
		err = &Error{Code: "project_read_only", Message: "当前成员没有项目写权限", Status: 403}
	}
	return project, revision, role, err
}

func projectRoleAccess(ctx context.Context, tx *sql.Tx, principal Principal, projectID string, lock bool) (Project, int64, string, error) {
	if principal.IsApplication() {
		return Project{}, 0, "", applicationOperationForbidden()
	}
	var project projectRow
	var revision int64
	var role string
	query := `SELECT ` + projectRowColumns + `, COALESCE(p.current_config_revision, 0), m.role
		FROM projects p
		JOIN project_members m ON (m.tenant_id, m.project_id) = (p.tenant_id, p.id)
		WHERE p.tenant_id = $1 AND p.id = $3 AND project_scope_is_active(p.tenant_id,p.id)
		AND m.member_id = $2 AND ` + tenantMemberActiveSQL
	if lock {
		// All writes take the project lock before checking mutable constraints or allocating outbox positions.
		query += " FOR UPDATE OF p, m"
	}
	err := tx.QueryRowContext(ctx, query, principal.TenantID, principal.MemberID, projectID).
		Scan(append(project.targets(), &revision, &role)...)
	if err == nil && lock {
		// The lock might have waited for a member or space lifecycle change after taking its statement snapshot.
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT project_scope_is_active($1,$3) AND `+tenantMemberActiveSQL,
			principal.TenantID, principal.MemberID, projectID).Scan(&active)
		if err == nil && !active {
			err = sql.ErrNoRows
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = missing("project_not_found", "项目不存在或无法访问")
	}
	return project.value(), revision, role, err
}

type scanner interface {
	Scan(...any) error
}

const projectRowColumns = `p.id, p.name, p.space_id, p.template_id, p.template_revision, p.lifecycle_revision`

type projectRow struct {
	project          Project
	templateID       sql.NullString
	templateRevision sql.NullInt64
}

func (row *projectRow) targets() []any {
	return []any{&row.project.ID, &row.project.Name, &row.project.SpaceID, &row.templateID, &row.templateRevision, &row.project.LifecycleRevision}
}

func (row *projectRow) value() Project {
	result := row.project
	result.TemplateID, result.TemplateRevision = row.templateID.String, row.templateRevision.Int64
	return result
}

func readRows[T any](rows *sql.Rows, fn func(scanner) (T, error)) ([]T, error) {
	defer rows.Close()
	result := make([]T, 0)
	for rows.Next() {
		item, err := fn(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func queryRows[T any](ctx context.Context, db queryer, fn func(scanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return readRows(rows, fn)
}

// Bulk configuration responses lack a record or form context for evaluating
// the caller's field roles. Scoped schema and form readers project this metadata.
func redactUnscopedFieldMetadata(fields []Field) []Field {
	if !slices.ContainsFunc(fields, func(field Field) bool {
		return field.Formula != nil || field.HelpText != "" || len(field.HelpLinks) != 0 || compoundChildrenHaveHelp(field.Children)
	}) {
		return fields
	}
	fields = slices.Clone(fields)
	for i := range fields {
		fields[i].Formula = nil
		fields[i].HelpText = ""
		fields[i].HelpLinks = nil
		fields[i].Children = redactCompoundChildHelp(fields[i].Children)
	}
	return fields
}

func redactRestrictedDefinitionData(definition *ProjectDefinition) {
	redactProjectNodeResources(definition)
	definition.TaskResources = nil
	definition.ReviewElements = nil
	definition.AggregateFields = nil
	definition.Workflows = slices.Clone(definition.Workflows)
	for i := range definition.Workflows {
		workflow := &definition.Workflows[i]
		workflow.NodeFlow = withoutNodeDeliverableGeneration(workflow.NodeFlow)
	}
	definition.Forms = slices.Clone(definition.Forms)
	for i := range definition.Forms {
		definition.Forms[i].DetailLayout = nil
	}
	definition.Fields = slices.Clone(definition.Fields)
	for i := range definition.Fields {
		definition.Fields[i].Formula = nil
		definition.Fields[i].HelpText = ""
		definition.Fields[i].HelpLinks = nil
		definition.Fields[i].Children = redactCompoundChildHelp(definition.Fields[i].Children)
	}
	definition.Types = slices.Clone(definition.Types)
	for i := range definition.Types {
		kind := &definition.Types[i]
		kind.VisibilityRules = nil
		kind.PlanDeliverables = withoutPlanDeliverableGeneration(kind.PlanDeliverables)
		if len(kind.ReadGroupIDs) != 0 {
			kind.WorkflowSelectionRules = nil
			kind.RoleDefaultRules = nil
			kind.RoleDefaultBusinessLineModes = nil
			kind.RoleAppearancePolicies = nil
			kind.CrossSpaceFields = nil
			kind.BusinessLineForm = nil
		}
		kind.FieldBindings = slices.Clone(kind.FieldBindings)
		for j := range kind.FieldBindings {
			binding := &kind.FieldBindings[j]
			if len(kind.ReadGroupIDs) != 0 || binding.HasReadRestrictions() {
				binding.DefaultValue = nil
			}
		}
	}
}

func loadProjectTypes(ctx context.Context, tx *sql.Tx, tenantID, projectID string) ([]Type, error) {
	return queryRows(ctx, tx, scanType, projectTypesQuery+` ORDER BY position, id`, tenantID, projectID)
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

func scanType(row scanner) (Type, error) {
	return scanTypeWithPrefix(row)
}

func scanTypeWithPrefix(row scanner, prefix ...any) (Type, error) {
	var result Type
	var fields, workflow, policy, readGroups, visibilityRules, overallSchedule []byte
	err := row.Scan(append(prefix, &result.ID, &result.Key, &result.Name, &result.IsTask, &result.Disabled, &result.WorkTimeTracking,
		&workflow, &result.Visibility, &policy, &readGroups, &visibilityRules, &overallSchedule, &fields)...)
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

const relationColumns = `id, name, reverse_name, source_type_id, target_type_id,
	COALESCE(target_field_id, ''), COALESCE(target_option_id, ''), source_max, target_max, hierarchy`

func scanRelation(row scanner) (Relation, error) {
	var item Relation
	err := row.Scan(&item.ID, &item.Name, &item.ReverseName, &item.SourceTypeID, &item.TargetTypeID,
		&item.TargetFieldID, &item.TargetOptionID, &item.SourceMax, &item.TargetMax, &item.Hierarchy)
	return item, err
}

func scanLink(row scanner) (Link, error) {
	var item Link
	err := row.Scan(&item.RelationID, &item.SourceID, &item.TargetID)
	return item, err
}

var recordColumns = `r.id, r.type_id, r.title, r.status, r.attributes, r.revision, COALESCE(t.owner_id::text, ''),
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

var recordQuery = `SELECT ` + recordColumns + recordFrom

func scanRecord(row scanner) (Record, error) {
	return scanRecordWithPrefix(row)
}

func scanRecordWithPrefix(row scanner, prefix ...any) (Record, error) {
	var result Record
	var values, assignees, predecessors, flow, roles, inactiveRoleIDs []byte
	var schedule Schedule
	var minutes sql.NullInt32
	if err := row.Scan(append(prefix, &result.ID, &result.TypeID, &result.Title, &result.Status, &values, &result.Revision,
		&result.OwnerID, &assignees, &schedule.StartDate, &schedule.DueDate, &minutes, &predecessors, &result.ArchivedAt,
		&result.WorkflowID, &flow,
		&roles, &result.BusinessLineID, &inactiveRoleIDs, &result.recoveredRevision,
		&result.DisplayCode, &result.HasNewWorkflowVersion)...); err != nil {
		return Record{}, err
	}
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
		if err := json.Unmarshal(inactiveRoleIDs, &result.inactiveRoleIDs); err != nil {
			return Record{}, err
		}
	}
	var snapshot recordFlowSnapshot
	if err := json.Unmarshal(flow, &snapshot); err != nil {
		return Record{}, err
	}
	applyRecordFlowSnapshot(snapshot, &result, result.WorkflowID)
	return result, nil
}

func findRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (Record, error) {
	return lookupRecord(ctx, tx, tenantID, projectID, recordID, false)
}

func findRecordIncludingArchived(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (Record, error) {
	return lookupRecord(ctx, tx, tenantID, projectID, recordID, true)
}

func lookupRecord(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, includeArchived bool) (Record, error) {
	if !ValidWorkItemID(recordID) {
		return Record{}, invisibleRecord()
	}
	query := recordQuery + ` WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = $3 AND ` +
		authzsql.RecordLifecycle(authzsql.Table("r"), recordReadLifecycle(!includeArchived))
	result, err := scanRecord(tx.QueryRowContext(ctx, query, tenantID, projectID, recordID))
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, invisibleRecord()
	}
	return result, err
}
