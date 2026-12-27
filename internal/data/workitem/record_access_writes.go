package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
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
	ids := mapKeys(values)
	slices.Sort(ids)
	fields, err := access.fieldPoliciesFor(ctx, record.TypeID, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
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

// The caller supplies request.viewer and request.candidates. An import can
// use the same predicate in its UPDATE after earlier savepoints have committed
// their edits to the transaction's graph.
const deniedCandidateSQL = ` CROSS JOIN LATERAL jsonb_to_recordset(request.candidates)
		AS patch(idx int,id uuid,kind text,assigned boolean,attrs jsonb,assignees text[],roles jsonb)
		LEFT JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,patch.id)
		LEFT JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,patch.kind)
		CROSS JOIN LATERAL (SELECT NULLIF(request.viewer,'') IS NOT NULL AND (COALESCE(r.created_by_member_id=request.viewer,false) OR patch.assigned) AS participant) candidate
		WHERE kind.id IS NULL OR ((kind.visibility='project' OR candidate.participant)
			AND project_record_audience_path_allows_with_candidate(r.tenant_id,r.project_id,r.id,
				r.created_by_member_id,COALESCE(patch.attrs,'null'::jsonb),kind.visibility_rules,request.viewer,ARRAY[r.id],
				candidate.participant,patch.assignees,COALESCE(patch.roles,'null'::jsonb))) IS NOT TRUE`

func (access recordAccess) audienceCandidates(records []workitembiz.Record) (string, error) {
	if access.admin {
		return "", nil
	}
	type candidate struct {
		Index     int                        `json:"idx"`
		ID        string                     `json:"id"`
		Type      string                     `json:"kind"`
		Assigned  bool                       `json:"assigned"`
		Values    map[string]json.RawMessage `json:"attrs"`
		Assignees []string                   `json:"assignees"`
		Roles     map[string][]string        `json:"roles"`
	}
	var candidates []candidate
	member := access.memberID()
	for i, r := range records {
		if r.ID == "" || access.facts != nil && access.facts.actions[r.ID].projectVisible {
			continue
		}
		assigned := member != "" && slices.Contains(r.AssigneeIDs, member)
		for _, role := range r.RoleAssignments {
			assigned = assigned || member != "" && slices.Contains(role, member)
		}
		candidates = append(candidates, candidate{i, r.ID, r.TypeID, assigned, r.Values, sliceOrEmpty(r.AssigneeIDs), r.RoleAssignments})
	}
	if len(candidates) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(candidates)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// Check each proposed record against the current graph. Positions distinguish
// duplicate import targets until the import's duplicate check has run.
func (access recordAccess) deniedAudiences(ctx context.Context, records []workitembiz.Record) (map[int]bool, error) {
	raw, err := access.audienceCandidates(records)
	if err != nil || raw == "" {
		return nil, err
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT patch.idx FROM (SELECT $3::text AS viewer,$4::jsonb AS candidates) request`+deniedCandidateSQL,
		access.actor.TenantID(), access.projectID, access.memberID(), raw)
	denied := make(map[int]bool)
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var index int
		if err := row.Scan(&index); err != nil {
			return struct{}{}, err
		}
		denied[index] = true
		return struct{}{}, nil
	})
	return denied, err
}

func (access recordAccess) checkProspectiveRecordAudience(ctx context.Context, record workitembiz.Record) error {
	denied, err := access.deniedAudiences(ctx, []workitembiz.Record{record})
	if err == nil && denied[0] {
		return recordAudienceForbidden()
	}
	return err
}

// A preview must reject a target its creator would be unable to read.
func (access recordAccess) checkProspectiveNewRecordAudience(ctx context.Context, record workitembiz.Record) error {
	if access.admin {
		return nil
	}
	values := record.Values
	if values == nil {
		values = map[string]json.RawMessage{}
	}
	value, err := json.Marshal(values)
	if err != nil {
		return err
	}
	roleAssignments := record.RoleAssignments
	if roleAssignments == nil {
		roleAssignments = map[string][]string{}
	}
	roles, err := json.Marshal(roleAssignments)
	if err != nil {
		return err
	}
	memberID := access.memberID()
	var allowed bool
	err = access.tx.QueryRowContext(ctx, `SELECT project_record_audience_path_allows_with_candidate(
		kind.tenant_id, kind.project_id, NULL::uuid,
		$4, $5::jsonb, kind.visibility_rules, $4, ARRAY[]::uuid[], $4 <> '', $6::text[], $7::jsonb)
		FROM entity_types kind
		WHERE (kind.tenant_id, kind.project_id, kind.id) = ($1, $2, $3)`,
		access.actor.TenantID(), access.projectID, record.TypeID, memberID, string(value), sliceOrEmpty(record.AssigneeIDs), string(roles)).Scan(&allowed)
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

func (access recordAccess) applyRecordRoleDefaults(ctx context.Context, kind configmodel.ProjectWorkItemType, explicit map[string][]string, record *workitembiz.Record, businessLineKey string, ancestorRoutingKeys ...string) error {
	if len(kind.RoleDefaultRules) == 0 {
		return nil
	}
	defaults, err := access.loadRecordRoleDefaults(ctx)
	if err != nil {
		return err
	}
	return workitemmodel.ApplyRecordRoleDefaultsFromBindings(kind, explicit, record, defaults.bindings, businessLineKey, ancestorRoutingKeys...)
}

func (access recordAccess) requireWorkItemRevision(ctx context.Context, recordID string, expected workitembiz.WorkItemRevision) error {
	current, err := access.selectedRevision(ctx, recordID, authzsql.Active)
	if err != nil {
		return err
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
		current, err := access.selectedRevision(ctx, recordID, authzsql.NotDeleted)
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
