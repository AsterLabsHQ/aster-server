package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

func (access recordAccess) allowsRecordFieldWrite(ctx context.Context, record workitembiz.Record, field recordFieldAccess, lock bool) (bool, error) {
	allowed, err := access.allowsRecordField(ctx, record, field.read, lock)
	if err != nil || !allowed {
		return allowed, err
	}
	return access.allowsRecordField(ctx, record, field.write, lock)
}

func (access recordAccess) checkFieldWrites(ctx context.Context, record workitembiz.Record, values map[string]json.RawMessage) error {
	if access.admin || len(values) == 0 {
		return nil
	}
	fields, err := access.fieldPoliciesFor(ctx, record.TypeID, mapKeys(values))
	if err != nil {
		return err
	}
	for id := range values {
		// Ordinary shape validation still rejects IDs outside the applicable definitions.
		field, exists := fields[id]
		if !exists {
			continue
		}
		allowed, err := access.allowsRecordFieldWrite(ctx, record, field, access.writing)
		if err != nil {
			return err
		}
		if !allowed {
			return forbidden("field_write_forbidden", "当前身份没有部分字段的读写权限")
		}
	}
	return nil
}

func (access recordAccess) checkPinnedFieldWrites(ctx context.Context, record workitembiz.Record, form *configmodel.RecordTransitionForm, values map[string]json.RawMessage) error {
	if err := access.checkFieldWrites(ctx, record, values); err != nil {
		return err
	}
	if access.admin || form == nil || len(values) == 0 {
		return nil
	}
	for _, field := range form.Fields {
		if _, submitted := values[field.ID]; !submitted {
			continue
		}
		allowed, err := access.allowsRecordFieldWrite(ctx, record, fieldDefinitionAccess(field), access.writing)
		if err != nil {
			return err
		}
		if !allowed {
			return forbidden("field_write_forbidden", "当前身份没有部分字段的读写权限")
		}
	}
	return nil
}

func recordAudienceForbidden() error {
	return forbidden("record_visibility_rule_forbidden", "此操作会使工作项超出当前身份的可见范围")
}

// A command that makes its own result subject to an audience that excludes the
// caller is rolled back, including mutations of workflow roles and node inputs.
func (access recordAccess) requireRecordAudienceAfterWrite(ctx context.Context, recordID string) error {
	if access.admin {
		return nil
	}
	const audienceSnapshot = ` FROM records r JOIN entity_types kind ON
		(kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3) AND kind.visibility_rules <> '[]'::jsonb`
	args := []any{access.actor.TenantID(), access.projectID, recordID, access.memberID()}
	if !access.actor.IsApplication() {
		var raw []byte
		err := access.tx.QueryRowContext(ctx, `SELECT to_jsonb(`+authzsql.RecordAudienceGroupIDsSQL+`)`+audienceSnapshot, args[:3]...).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var groups []string
		if err := json.Unmarshal(raw, &groups); err != nil {
			return err
		}
		if err := access.lockRecordVisibilityGroups(ctx, groups); err != nil {
			return err
		}
	}
	var denied bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1`+audienceSnapshot+
		` AND NOT `+authzsql.TypeAudience(authzsql.Table("r"), authzsql.Table("kind"), authzsql.Param(4))+`)`, args...).Scan(&denied)
	if err == nil && denied {
		return recordAudienceForbidden()
	}
	return err
}

func (access recordAccess) checkAutomationRecordAudience(ctx context.Context, record workitembiz.Record) error {
	attributes, err := json.Marshal(record.Values)
	if err != nil {
		return err
	}
	var recordID any
	if record.ID != "" {
		recordID = record.ID
	}
	var allowed bool
	err = access.tx.QueryRowContext(ctx, `SELECT project_record_audience_allows(tenant_id, project_id,
		$4::uuid, NULL, $5::jsonb, visibility_rules, NULL)
		FROM entity_types WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		access.actor.TenantID(), access.projectID, record.TypeID, recordID, string(attributes)).Scan(&allowed)
	if err == nil && !allowed {
		return recordAudienceForbidden()
	}
	return err
}

// Check the proposed values and assignees against the current audience graph.
// Apply subsequently checks every row against the graph after all writes.
func (access recordAccess) checkProspectiveRecordAudience(ctx context.Context, record workitembiz.Record) error {
	if access.admin {
		return nil
	}
	value, err := json.Marshal(record.Values)
	if err != nil {
		return err
	}
	roles, err := json.Marshal(record.RoleAssignments)
	if err != nil {
		return err
	}
	memberID := access.memberID()
	assigned := memberID != "" && slices.Contains(record.AssigneeIDs, memberID)
	for _, role := range record.RoleAssignments {
		assigned = assigned || (memberID != "" && slices.Contains(role, memberID))
	}
	var allowed bool
	err = access.tx.QueryRowContext(ctx, `SELECT
		(kind.visibility = 'project' OR candidate.participant)
		AND project_record_audience_path_allows_with_candidate(r.tenant_id, r.project_id, r.id,
			r.created_by_member_id, $6::jsonb, kind.visibility_rules, $4, ARRAY[r.id], candidate.participant, $7::text[], $8::jsonb)
		FROM records r JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (r.tenant_id, r.project_id, r.type_id)
		CROSS JOIN LATERAL (SELECT NULLIF($4, '') IS NOT NULL AND (COALESCE(r.created_by_member_id = $4, false) OR $5) AS participant) candidate
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`,
		access.actor.TenantID(), access.projectID, record.ID, memberID, assigned, string(value), sliceOrEmpty(record.AssigneeIDs), string(roles)).Scan(&allowed)
	if err == nil && !allowed {
		return recordAudienceForbidden()
	}
	return err
}

func validateExpectedRoleDefaultsRevision(expected *int64) error {
	if expected != nil && *expected < 0 {
		return invalid("invalid_revision", "预期人员映射修订号须为非负整数")
	}
	return nil
}

func (access recordAccess) checkExpectedRoleDefaultsRevision(ctx context.Context, expected *int64) error {
	if expected == nil {
		return nil
	}
	snapshot, err := access.loadRecordRoleDefaults(ctx)
	if err != nil {
		return err
	}
	if snapshot.revision != *expected {
		return conflict("stale_role_defaults_revision", "项目默认人员映射已更新，请刷新创建表单后重试")
	}
	return nil
}

const roleDefaultBusinessLineUnion = "union"

func (access recordAccess) applyRecordRoleDefaults(ctx context.Context, kind configmodel.ProjectWorkItemType, explicit map[string][]string, record *workitembiz.Record, businessLineKey string, ancestorRoutingKeys ...string) error {
	if len(kind.RoleDefaultRules) == 0 {
		return nil
	}
	defaults, err := access.loadRecordRoleDefaults(ctx)
	if err != nil {
		return err
	}
	return applyRecordRoleDefaultsFromBindings(kind, explicit, record, defaults.bindings, businessLineKey, ancestorRoutingKeys...)
}

func applyRecordRoleDefaultsFromBindings(kind configmodel.ProjectWorkItemType, explicit map[string][]string, record *workitembiz.Record, bindings map[string][]string,
	businessLineKey string, ancestorRoutingKeys ...string,
) error {
	roles := indexBy(record.RoleDefinitions, func(role configmodel.ProjectRoleDefinition) string { return role.ID })
	lineDistance := make(map[string]int, len(ancestorRoutingKeys)+1)
	lineDistance[businessLineKey] = 0
	for i, key := range ancestorRoutingKeys {
		if _, seen := lineDistance[key]; !seen {
			lineDistance[key] = i + 1
		}
	}
	fallbackDistance := len(ancestorRoutingKeys) + 1
	type matchedRoleDefault struct {
		distance int
		people   []string
	}
	matches := make(map[string]matchedRoleDefault, len(roles))
	for _, rule := range kind.RoleDefaultRules {
		_, supplied := explicit[rule.RoleID]
		if _, known := roles[rule.RoleID]; !known || supplied || (rule.WorkflowID != "" && rule.WorkflowID != record.WorkflowID) {
			continue
		}
		mode := kind.RoleDefaultBusinessLineModes[rule.RoleID]
		distance := 0
		if mode == "" {
			if rule.BusinessLineKey != "" && rule.BusinessLineKey != businessLineKey {
				continue
			}
		} else if rule.BusinessLineKey == "" {
			distance = fallbackDistance
		} else {
			var eligible bool
			distance, eligible = lineDistance[rule.BusinessLineKey]
			if !eligible {
				continue
			}
		}
		if !recordCreationRuleMatches(rule.Conditions, "", "", record.Values) {
			continue
		}
		people := bindings[rule.BindingKey]
		if previous, matched := matches[rule.RoleID]; matched {
			if mode == roleDefaultBusinessLineUnion && distance != fallbackDistance && previous.distance != fallbackDistance {
				previous.people = append(previous.people, people...)
				matches[rule.RoleID] = previous
				continue
			}
			if distance >= previous.distance {
				continue
			}
		}
		if mode == roleDefaultBusinessLineUnion {
			people = slices.Clone(people)
		}
		matches[rule.RoleID] = matchedRoleDefault{distance, people}
	}
	for _, role := range record.RoleDefinitions {
		people := matches[role.ID].people
		if len(people) == 0 || (!role.Multiple && len(people) > 1) {
			continue
		}
		if kind.RoleDefaultBusinessLineModes[role.ID] == roleDefaultBusinessLineUnion {
			slices.Sort(people)
			people = slices.Compact(people)
			if len(people) > maxProjectRoleDefaultMembers {
				return invalid("role_default_union_too_large", "合并后的角色默认人员不能超过 50 人")
			}
		}
		if record.RoleAssignments == nil {
			record.RoleAssignments = make(map[string][]string)
		}
		record.RoleAssignments[role.ID] = people
	}
	return nil
}

func (access recordAccess) requireWorkItemRevision(ctx context.Context, recordID string, expected workitembiz.WorkItemRevision) error {
	var current workitembiz.WorkItemRevision
	if access.checking != nil {
		current = access.checking.revisions[recordID]
	} else {
		var err error
		if current, err = access.workItemRevision(ctx, recordID, authzsql.Active); err != nil {
			return err
		}
	}
	if current != expected {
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

func (access recordAccess) workItemRecycleRevision(recordID string, stamp string) workitembiz.WorkItemRevision {
	input := strings.Join([]string{
		"work-item-recover-v1", access.actor.TenantID(), access.projectID, recordID, access.memberID(),
		stamp,
	}, "\x00")
	digest := sha256.Sum256([]byte(input))
	return workitembiz.WorkItemRevision(hex.EncodeToString(digest[:]))
}

func (access recordAccess) workItemRecycleBatchRevisions(ctx context.Context, ids []string) ([]WorkItemBatchItem, error) {
	rows, err := access.tx.QueryContext(ctx, `SELECT r.id,r.record_recycle_stamp::text FROM unnest($3::uuid[]) WITH ORDINALITY AS selected(id,position)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,selected.id)
		WHERE `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted)+` ORDER BY selected.position`,
		access.actor.TenantID(), access.projectID, ids)
	items, err := scanRows(rows, err, func(row scanner) (WorkItemBatchItem, error) {
		var id string
		var stamp string
		if err := row.Scan(&id, &stamp); err != nil {
			return WorkItemBatchItem{}, err
		}
		return WorkItemBatchItem{ID: id, Revision: access.workItemRecycleRevision(id, stamp)}, nil
	})
	if err == nil && len(items) != len(ids) {
		return nil, invisibleRecord()
	}
	return items, err
}

func (access recordAccess) lifecycleResultRevisions(ctx context.Context, ids []string) ([]WorkItemBatchItem, error) {
	revisions, err := access.loadWorkItemRevisions(ctx, ids, authzsql.NotDeleted)
	if err != nil {
		return nil, err
	}
	items := make([]WorkItemBatchItem, 0, len(ids))
	for _, id := range ids {
		items = append(items, WorkItemBatchItem{ID: id, Revision: revisions[id]})
	}
	return items, nil
}

func (access recordAccess) requireLifecycleRevision(ctx context.Context, recordID, action string, expected workitembiz.WorkItemRevision) error {
	var revision workitembiz.WorkItemRevision
	if action == recordRecoverAction {
		items, err := access.workItemRecycleBatchRevisions(ctx, []string{recordID})
		if err != nil {
			return err
		}
		revision = items[0].Revision
	} else {
		current, err := access.workItemRevision(ctx, recordID, authzsql.NotDeleted)
		if err != nil {
			return err
		}
		revision = current
	}
	if revision != expected {
		return staleRecordRecycleRevision()
	}
	return nil
}

func tenantAdminRequired() error {
	return forbidden("tenant_admin_required", "需要租户管理员权限")
}

func recordLifecycleTopologyAuthorityRequired() error {
	return forbidden("record_lifecycle_topology_authority_required", "此操作需要租户管理员和当前项目管理员权限")
}

func recordLifecycleBlocked() error {
	return conflict("record_lifecycle_blocked", "该事项仍被其他内容引用，请联系管理员处理")
}

func requireTenantAdmin(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor) error {
	if actor.MemberID() == "" || actor.IsApplication() {
		return tenantAdminRequired()
	}
	var allowed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tenant_admins a
		JOIN tenant_members m ON (m.tenant_id, m.id) = (a.tenant_id, a.member_id)
		LEFT JOIN users u ON u.id = m.user_id
		WHERE a.tenant_id = $1 AND a.member_id = $2 AND m.disabled_at IS NULL
		AND (m.user_id IS NULL OR u.status = 'active'))`,
		actor.TenantID(), actor.MemberID()).Scan(&allowed)
	if err == nil && !allowed {
		return tenantAdminRequired()
	}
	return err
}

func tenantAdminSubject(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor) (authz.Subject, error) {
	if err := requireTenantAdmin(ctx, tx, actor); err != nil {
		return authz.Subject{}, err
	}
	if actor.Subject == (authz.Subject{}) {
		return authz.Subject{}, tenantAdminRequired()
	}
	return actor.Subject, nil
}

func lockTenantAdminSubject(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor) (authz.Subject, error) {
	if actor.MemberID() == "" || actor.IsApplication() {
		return authz.Subject{}, tenantAdminRequired()
	}
	if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
		return authz.Subject{}, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT account.id
		FROM tenant_members member JOIN users account ON account.id = member.user_id
		WHERE (member.tenant_id, member.id) = ($1, $2) FOR SHARE OF account`, actor.TenantID(), actor.MemberID()); err != nil {
		return authz.Subject{}, err
	}
	var grantMemberID string
	err := tx.QueryRowContext(ctx, `SELECT member_id FROM tenant_admins
		WHERE (tenant_id, member_id) = ($1, $2) FOR SHARE`, actor.TenantID(), actor.MemberID()).Scan(&grantMemberID)
	if errors.Is(err, sql.ErrNoRows) {
		return authz.Subject{}, tenantAdminRequired()
	}
	if err != nil {
		return authz.Subject{}, err
	}
	return tenantAdminSubject(ctx, tx, actor)
}

func requireCompleteProjectTenantAdmin(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, write bool, denied error) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	var err error
	if write {
		_, err = lockTenantAdminSubject(ctx, tx, actor)
	} else {
		_, err = tenantAdminSubject(ctx, tx, actor)
	}
	var problem *errs.Error
	if errors.As(err, &problem) && problem.Code == "tenant_admin_required" {
		return denied
	}
	return err
}

func localRecordVisibleSQL(alias, tenantExpr, projectExpr, recordExpr string, memberParam, adminParam int, lifecycle authzsql.Lifecycle) string {
	return `EXISTS (
		SELECT 1 FROM records ` + alias + `
		WHERE (` + alias + `.tenant_id, ` + alias + `.project_id, ` + alias + `.id) = (` + tenantExpr + `, ` + projectExpr + `, ` + recordExpr + `)
		AND ` + authzsql.RowVisible(authzsql.Table(alias), authzsql.Param(memberParam), authzsql.Param(adminParam), lifecycle) + `
	)`
}

func localPlanNodeVisibleSQL(alias, tenantExpr, projectExpr, recordExpr, nodeExpr string, adminParam int) string {
	return `(` + nodeExpr + ` = '' OR $` + strconv.Itoa(adminParam) + `::boolean OR NOT EXISTS (
		SELECT 1 FROM records ` + alias + `_r
		JOIN project_record_flows ` + alias + `_f ON (` + alias + `_f.tenant_id, ` + alias + `_f.project_id, ` + alias + `_f.config_revision, ` + alias + `_f.type_id, ` + alias + `_f.flow_key)
			= (` + alias + `_r.tenant_id, ` + alias + `_r.project_id, ` + alias + `_r.flow_config_revision, ` + alias + `_r.type_id, ` + alias + `_r.flow_key)
		WHERE (` + alias + `_r.tenant_id, ` + alias + `_r.project_id, ` + alias + `_r.id) = (` + tenantExpr + `, ` + projectExpr + `, ` + recordExpr + `)
		AND (` + alias + `_f.snapshot #> '{nodeFlow,nodes}') @> jsonb_build_array(jsonb_build_object('id', ` + nodeExpr + `, 'restricted', true))
	))`
}

// recordVisibleInAnyProjectSQL tests whether the member can read the record at
// (tenantExpr, projectExpr, recordExpr), including across projects, and that any
// referenced workflow node is not hidden from a non-administrator.
func recordVisibleInAnyProjectSQL(alias, tenantExpr, projectExpr, recordExpr, nodeExpr string, memberParam int, lifecycle authzsql.Lifecycle) string {
	p := strconv.Itoa(memberParam)
	nodeCheck := ""
	if nodeExpr != "" {
		nodeCheck = ` AND (` + nodeExpr + ` = '' OR ` + alias + `_m.role = 'admin' OR NOT EXISTS (
			SELECT 1 FROM project_record_flows ` + alias + `_f
			WHERE (` + alias + `_f.tenant_id, ` + alias + `_f.project_id, ` + alias + `_f.config_revision, ` + alias + `_f.type_id, ` + alias + `_f.flow_key)
				= (` + alias + `.tenant_id, ` + alias + `.project_id, ` + alias + `.flow_config_revision, ` + alias + `.type_id, ` + alias + `.flow_key)
			AND (` + alias + `_f.snapshot #> '{nodeFlow,nodes}') @> jsonb_build_array(jsonb_build_object('id', ` + nodeExpr + `, 'restricted', true))
		))`
	}
	return `EXISTS (
		SELECT 1 FROM records ` + alias + `
		JOIN active_projects ` + alias + `_p ON (` + alias + `_p.tenant_id, ` + alias + `_p.id) = (` + alias + `.tenant_id, ` + alias + `.project_id)
		JOIN project_members ` + alias + `_m ON (` + alias + `_m.tenant_id, ` + alias + `_m.project_id) = (` + alias + `_p.tenant_id, ` + alias + `_p.id)
		WHERE (` + alias + `.tenant_id, ` + alias + `.project_id, ` + alias + `.id) = (` + tenantExpr + `, ` + projectExpr + `, ` + recordExpr + `)
		AND ` + alias + `_m.member_id = $` + p + `
		AND ` + alias + `_p.current_config_revision IS NOT NULL
		AND ` + authzsql.RowVisible(authzsql.Table(alias), authzsql.Param(memberParam), authzsql.Ref(alias+"_m.role = 'admin'"), lifecycle) + nodeCheck + `
	)`
}

// localDeletedRecordVisibleSQL tests whether a soft-deleted record in the
// current project is visible to the caller in the recycle bin.
func localDeletedRecordVisibleSQL(alias, tenantExpr, projectExpr, recordExpr string, memberParam, adminParam int) string {
	pMember := strconv.Itoa(memberParam)
	pAdmin := strconv.Itoa(adminParam)
	rule := authzsql.RuleColumn(authzsql.Table(alias+"_pol"), "rule")
	groupGrant := authzsql.ActivePermissionGroup(
		authzsql.Column(authzsql.Table(alias), "tenant_id"),
		authzsql.Column(authzsql.Table(alias), "project_id"),
		authzsql.Param(memberParam),
		authzsql.ActionGroupIDs(rule),
	)
	return `EXISTS (
		SELECT 1 FROM records ` + alias + `
		WHERE (` + alias + `.tenant_id, ` + alias + `.project_id, ` + alias + `.id) = (` + tenantExpr + `, ` + projectExpr + `, ` + recordExpr + `)
		AND ` + authzsql.RecordLifecycle(authzsql.Table(alias), authzsql.Deleted) + `
		AND ($` + pAdmin + `::boolean OR (
			` + authzsql.RowVisible(authzsql.Table(alias), authzsql.Param(memberParam), authzsql.Ref("false"), authzsql.Deleted) + `
			AND EXISTS (
				SELECT 1 FROM entity_types ` + alias + `_kind
				CROSS JOIN LATERAL (SELECT ` + alias + `_kind.action_policy->'recover' AS rule) ` + alias + `_pol
				WHERE (` + alias + `_kind.tenant_id, ` + alias + `_kind.project_id, ` + alias + `_kind.id) = (` + alias + `.tenant_id, ` + alias + `.project_id, ` + alias + `.type_id)
				AND jsonb_typeof(` + alias + `_pol.rule) = 'object'
				AND NULLIF(($` + pMember + `)::text, '') IS NOT NULL
				AND COALESCE((
					(` + alias + `_pol.rule->'projectEditors' = 'true'::jsonb)
					OR (` + alias + `_pol.rule->'creator' = 'true'::jsonb AND ` + alias + `.created_by_member_id = ($` + pMember + `)::text)
					OR (` + alias + `_pol.rule->'assignees' = 'true'::jsonb AND EXISTS (
						SELECT 1 FROM record_assignees ` + alias + `_asg
						WHERE (` + alias + `_asg.tenant_id, ` + alias + `_asg.project_id, ` + alias + `_asg.record_id, ` + alias + `_asg.member_id)
							= (` + alias + `.tenant_id, ` + alias + `.project_id, ` + alias + `.id, ($` + pMember + `)::text)))
					OR (jsonb_typeof(` + alias + `_pol.rule->'roleIds') = 'array' AND ` + authzsql.ActionRoleGrant(authzsql.Table(alias), authzsql.Param(memberParam), rule) + `)
					OR ` + groupGrant + `
				), false)
			)
		))
	)`
}

func (access recordAccess) hasVisibleMilestoneTaskConflict(ctx context.Context, taskID, dueDate string) (bool, error) {
	if access.admin {
		return true, nil
	}
	if dueDate == "" {
		return false, nil
	}
	var visible bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM record_node_task_bindings binding
		JOIN records r ON `+planningtx.CurrentRecordTaskNodeScopeSQL+`
		JOIN project_record_flows flow ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
			= (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
		JOIN LATERAL (
			SELECT p.flow_config_revision, p.flow_key, p.node_schedules
			FROM record_plan_revisions p
			WHERE (p.tenant_id, p.project_id, p.record_id) = (r.tenant_id, r.project_id, r.id)
			ORDER BY p.revision DESC LIMIT 1
		) plan ON (plan.flow_config_revision, plan.flow_key) = (r.flow_config_revision, r.flow_key)
		CROSS JOIN LATERAL jsonb_array_elements(plan.node_schedules) AS item(schedule)
		WHERE (binding.tenant_id, binding.project_id, binding.task_id) = ($1, $2, $3)
			AND item.schedule->>'nodeId' = binding.owner_node_id
			AND (flow.snapshot #> '{nodeFlow,nodes}') @> jsonb_build_array(jsonb_build_object('id', binding.owner_node_id, 'milestone', true))
			AND NULLIF(item.schedule #>> '{schedule,dueDate}', '')::date < $4::date
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Ref("false"), authzsql.NotDeleted)+`
			AND NOT ((flow.snapshot #> '{nodeFlow,nodes}') @> jsonb_build_array(jsonb_build_object('id', binding.owner_node_id, 'restricted', true)))
	)`, access.actor.TenantID(), access.projectID, taskID, dueDate, access.memberID()).Scan(&visible)
	return visible, err
}

func (access recordAccess) canReadTaskTemplateSelector(ctx context.Context, parent workitembiz.Record, fieldID string, lock bool) (bool, error) {
	if access.admin {
		return true, nil
	}
	fields, err := access.fieldPolicies(ctx, parent.TypeID)
	if err != nil {
		return false, err
	}
	field, exists := fields[fieldID]
	if !exists {
		return false, nil
	}
	return access.allowsRecordField(ctx, parent, field.read, lock)
}

func requireCompleteProjectAdmin(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, lock bool, denied error) (int64, error) {
	revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, lock)
	if err != nil {
		return 0, err
	}
	if role != "admin" {
		return 0, denied
	}
	if revision == 0 {
		return 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	return revision, nil
}

// manageProjectConfiguration grants project and space administrators authority
// over this project's configuration. memberRole remains the actor's actual
// project role for callers that also need to enforce work item access.
func manageProjectConfiguration(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string, write bool) (revision int64, memberRole string, err error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, "project_definition.manage")
	if err != nil {
		return 0, "", err
	}
	if write {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return 0, "", err
		}
	}
	const query = `SELECT COALESCE(p.current_config_revision, 0), p.space_id, COALESCE(m.role, ''), COALESCE(s.role, '')
		FROM projects p
		JOIN tenant_members tm ON (tm.tenant_id,tm.id)=(p.tenant_id,$2)
		LEFT JOIN project_members m ON (m.tenant_id,m.project_id,m.member_id)=(p.tenant_id,p.id,tm.id)
		LEFT JOIN space_effective_members s ON (s.tenant_id,s.space_id,s.member_id)=(p.tenant_id,p.space_id,tm.id)
		WHERE (p.tenant_id,p.id)=($1,$3) AND project_scope_is_active(p.tenant_id,p.id)
		AND (m.role IS NOT NULL OR s.role = 'admin') AND ` + tenantMemberActiveSQL
	var spaceID, projectRole string
	read := func(lock bool) error {
		var err error
		if lock {
			err = scope.Transaction().QueryRowContext(ctx, query+" FOR UPDATE OF p", scope.Subject().TenantID(), scope.Subject().MemberID(), scope.ProjectID()).
				Scan(&revision, &spaceID, &memberRole, &projectRole)
		} else {
			err = scope.Transaction().QueryRowContext(ctx, query, scope.Subject().TenantID(), scope.Subject().MemberID(), scope.ProjectID()).
				Scan(&revision, &spaceID, &memberRole, &projectRole)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return missing("project_not_found", "项目不存在或无法访问")
		}
		return err
	}
	if err := read(write); err != nil {
		return 0, "", err
	}
	if write {
		if err := read(false); err != nil {
			return 0, "", err
		}
		if memberRole != "admin" && projectRole == "admin" {
			// Hold the home space after the project to serialize changes to
			// effective space membership with this mutation.
			if err := tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE (tenant_id,id)=($1,$2) FOR UPDATE`,
				actor.TenantID(), spaceID).Scan(&spaceID); err != nil {
				return 0, "", err
			}
			if err := read(false); err != nil {
				return 0, "", err
			}
		}
	}
	if memberRole != "admin" && projectRole != "admin" {
		return 0, "", forbidden("project_admin_required", "需要项目或空间管理员权限")
	}
	return revision, memberRole, nil
}
