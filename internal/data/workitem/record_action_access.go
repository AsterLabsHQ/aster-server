package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

type recordActionAccess struct {
	policy          configmodel.WorkItemActionPolicy
	creatorMemberID string
	projectVisible  bool
}

type recordRoleDefaultsSnapshot struct {
	revision int64
	bindings map[string][]string
}

func (access recordAccess) loadRecordRoleDefaults(ctx context.Context) (*recordRoleDefaultsSnapshot, error) {
	snapshot := access.roleDefaults
	if snapshot == nil {
		snapshot = &recordRoleDefaultsSnapshot{}
	}
	if snapshot.bindings == nil {
		bindings, err := loadProjectRoleDefaultBindings(ctx, access.tx, access.actor.TenantID(), access.projectID)
		if err != nil {
			return nil, err
		}
		snapshot.revision = bindings.Revision
		snapshot.bindings = make(map[string][]string, len(bindings.Bindings))
		for _, binding := range bindings.Bindings {
			snapshot.bindings[binding.Key] = binding.MemberIDs
		}
	}
	return snapshot, nil
}

func fieldDefinitionAccess(field configmodel.Field) recordFieldAccess {
	return recordFieldAccess{
		id:    field.ID,
		read:  recordFieldGrant{roles: field.ReadRoleIDs, groups: field.ReadGroupIDs},
		write: recordFieldGrant{roles: field.WriteRoleIDs, groups: field.WriteGroupIDs},
	}
}

func (access recordAccess) allowsRecordField(ctx context.Context, record workitembiz.Record, grant recordFieldGrant, lock bool) (bool, error) {
	if access.admin || (len(grant.roles) == 0 && len(grant.groups) == 0) {
		return true, nil
	}
	memberID := access.memberID()
	if memberID != "" && slices.ContainsFunc(grant.roles, func(id string) bool {
		return slices.Contains(record.RoleAssignments[id], memberID)
	}) {
		return true, nil
	}
	return access.matchesGroups(ctx, grant.groups, lock)
}

func (access recordAccess) readableRecordFieldIDs(ctx context.Context, record workitembiz.Record) (map[string]bool, error) {
	return access.readableRecordFieldIDsWithLock(ctx, record, false)
}

func (access recordAccess) readableRecordFieldIDsWithLock(ctx context.Context, record workitembiz.Record, lock bool) (map[string]bool, error) {
	if access.admin {
		return nil, nil
	}
	fields, err := access.fieldPoliciesFor(ctx, record.TypeID, mapKeys(record.Values))
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool, len(fields))
	ids := maps.Keys(fields)
	if lock {
		ids = slices.Values(slices.Sorted(ids))
	}
	for id := range ids {
		allowed, err := access.allowsRecordField(ctx, record, fields[id].read, lock)
		if err != nil {
			return nil, err
		}
		if allowed {
			readable[id] = true
		}
	}
	return readable, nil
}

func (access recordAccess) readableAllRecordFieldIDs(ctx context.Context, record workitembiz.Record) (map[string]bool, error) {
	if access.admin {
		return nil, nil
	}
	fields, err := access.allFieldPolicies(ctx, record.TypeID)
	if err != nil {
		return nil, err
	}
	readable := make(map[string]bool, len(fields))
	for id, field := range fields {
		allowed, err := access.allowsRecordField(ctx, record, field.read, false)
		if err != nil {
			return nil, err
		}
		if allowed {
			readable[id] = true
		}
	}
	return readable, nil
}

func (access recordAccess) projectRecordFieldValues(ctx context.Context, record workitembiz.Record, values map[string]json.RawMessage) (map[string]json.RawMessage, error) {
	if access.admin || len(values) == 0 {
		return values, nil
	}
	readable, err := access.readableRecordFieldIDs(ctx, record)
	if err != nil {
		return nil, err
	}
	result := make(map[string]json.RawMessage, len(values))
	for id, value := range values {
		if readable[id] {
			result[id] = value
		}
	}
	return result, nil
}

func (access recordAccess) projectFieldForm(ctx context.Context, record workitembiz.Record, form *configmodel.RecordTransitionForm) (*configmodel.RecordTransitionForm, error) {
	if access.admin || form == nil {
		return form, nil
	}
	readable, err := access.readableRecordFieldIDs(ctx, record)
	if err != nil {
		return nil, err
	}
	projected := *form
	projected.Fields = make([]configmodel.Field, 0, len(form.Fields))
	for _, field := range form.Fields {
		if !readable[field.ID] {
			continue
		}
		allowed, err := access.allowsRecordField(ctx, record, fieldDefinitionAccess(field).read, false)
		if err != nil {
			return nil, err
		}
		if allowed {
			projected.Fields = append(projected.Fields, field)
		}
	}
	return &projected, nil
}

func (access recordAccess) projectRecord(ctx context.Context, record workitembiz.Record) (workitembiz.Record, error) {
	records := []workitembiz.Record{record}
	if err := access.projectRecords(ctx, records); err != nil {
		return workitembiz.Record{}, err
	}
	return records[0], nil
}

func (access recordAccess) projectRecords(ctx context.Context, records []workitembiz.Record) error {
	if err := access.projectRecordsFormulaValues(ctx, records); err != nil {
		return err
	}
	for i := range records {
		records[i].SetInactiveRoleIDs(nil)
	}
	if access.admin {
		return nil
	}
	for i := range records {
		record := &records[i]
		record.FlowTransitions = slices.Clone(record.FlowTransitions)
		for index := range record.FlowTransitions {
			transition := &record.FlowTransitions[index]
			form, err := access.projectFieldForm(ctx, *record, transition.Form)
			if err != nil {
				return err
			}
			transition.Form = form
		}
	}
	return access.projectRecordReferences(ctx, records)
}

func (access recordAccess) projectRecordReferences(ctx context.Context, records []workitembiz.Record) error {
	references := make(map[string]struct{})
	for _, record := range records {
		if record.OwnerID != "" {
			references[record.OwnerID] = struct{}{}
		}
		for _, id := range record.PredecessorIDs {
			references[id] = struct{}{}
		}
	}
	if len(references) == 0 {
		return nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT r.id FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2 AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Ref("false"), authzsql.NotDeleted)+` AND r.id = ANY($4::uuid[])`,
		access.actor.TenantID(), access.projectID, access.memberID(), slices.Collect(maps.Keys(references)))
	visible, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return err
	}
	visibleIDs := make(map[string]bool, len(visible))
	for _, id := range visible {
		visibleIDs[id] = true
	}
	for i := range records {
		record := &records[i]
		if !visibleIDs[record.OwnerID] {
			record.OwnerID = ""
		}
		record.PredecessorIDs = slices.DeleteFunc(slices.Clone(record.PredecessorIDs), func(id string) bool {
			return !visibleIDs[id]
		})
	}
	return nil
}

func (access recordAccess) loadWorkItemRevisions(ctx context.Context, recordIDs []string, lifecycle authzsql.Lifecycle) (map[string]workitembiz.WorkItemRevision, error) {
	if len(recordIDs) == 0 {
		return map[string]workitembiz.WorkItemRevision{}, nil
	}
	targets := make([]workItemRevisionTarget, 0, len(recordIDs))
	for _, id := range recordIDs {
		targets = append(targets, workItemRevisionTarget{
			workItemRevisionKey: workItemRevisionKey{projectID: access.projectID, recordID: id},
			admin:               access.admin,
		})
	}
	scoped, err := loadWorkItemRevisionScope(ctx, access.tx, access.actor, targets, lifecycle)
	if err != nil {
		return nil, err
	}
	revisions := make(map[string]workitembiz.WorkItemRevision, len(scoped))
	for key, revision := range scoped {
		revisions[key.recordID] = revision
	}
	return revisions, nil
}

// The current project policy applies even to records that retain an older workflow.
func (access recordAccess) loadRecordActionAccess(ctx context.Context, recordID string) (recordActionAccess, error) {
	if access.admin {
		return recordActionAccess{}, nil
	}
	if access.checking != nil {
		return access.checking.actions[recordID], nil
	}
	return access.loadCurrentRecordActionAccess(ctx, recordID)
}

func (access recordAccess) loadCurrentRecordActionAccess(ctx context.Context, recordID string) (recordActionAccess, error) {
	actions, err := access.loadRecordActions(ctx, []string{recordID})
	action, found := actions[recordID]
	if err == nil && !found {
		err = sql.ErrNoRows
	}
	return action, err
}

func (access recordAccess) loadRecordActions(ctx context.Context, recordIDs []string) (map[string]recordActionAccess, error) {
	rows, err := access.tx.QueryContext(ctx, `SELECT r.id, kind.action_policy, COALESCE(r.created_by_member_id, ''),
		kind.visibility = 'project' AND cardinality(kind.read_group_ids) = 0 AND kind.visibility_rules = '[]'::jsonb
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE r.tenant_id=$1 AND r.project_id=$2 AND r.id=ANY($3::uuid[])`, access.actor.TenantID(), access.projectID, recordIDs)
	actions := make(map[string]recordActionAccess, len(recordIDs))
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id string
		var raw []byte
		var action recordActionAccess
		err := row.Scan(&id, &raw, &action.creatorMemberID, &action.projectVisible)
		if err == nil && len(raw) != 0 {
			err = json.Unmarshal(raw, &action.policy)
		}
		actions[id] = action
		return struct{}{}, err
	})
	return actions, err
}

func (action recordActionAccess) require(ctx context.Context, access recordAccess, record workitembiz.Record, rule *configmodel.WorkItemActionRule, lockGroups bool) error {
	allowed, err := action.allows(ctx, access, record, rule, lockGroups)
	if err != nil {
		return err
	}
	if !allowed {
		return recordActionForbidden()
	}
	return nil
}

// allowsRemoval is the rule for archiving and deleting. Without a configured
// rule only administrators of the project may do it.
func (action recordActionAccess) allowsRemoval(ctx context.Context, access recordAccess, record workitembiz.Record, rule *configmodel.WorkItemActionRule, lockGroups bool) (bool, error) {
	if rule == nil {
		return access.admin, nil
	}
	return action.allows(ctx, access, record, rule, lockGroups)
}

func (action recordActionAccess) requireArchive(ctx context.Context, access recordAccess, record workitembiz.Record) error {
	allowed, err := action.allowsRemoval(ctx, access, record, action.policy.Archive, access.writing)
	if err == nil && !allowed {
		return recordActionForbidden()
	}
	return err
}

// lifecycleActions names what the member may do with an item in its current
// state. The item can still have dependencies that prevent it.
func (action recordActionAccess) lifecycleActions(ctx context.Context, access recordAccess, record workitembiz.Record) ([]string, error) {
	actions := []string{}
	if access.actor.IsApplication() || !access.admin && !access.projectEditor {
		return actions, nil
	}
	name, rule, allows := workitemmodel.RecordCapabilityArchive, action.policy.Archive, action.allowsRemoval
	if record.ArchivedAt != nil {
		name, rule, allows = workitemmodel.RecordCapabilityUnarchive, action.policy.Restore, action.allows
	}
	allowed, err := allows(ctx, access, record, rule, false)
	if err != nil {
		return nil, err
	}
	if allowed {
		actions = append(actions, name)
	}
	if record.ArchivedAt == nil {
		human, err := authzread.IsHumanMemberTx(ctx, access.tx, access.actor.Subject)
		if err != nil {
			return nil, err
		}
		if human {
			if record.Termination == nil {
				if statusCategory(record.Workflow, record.Status) != "done" {
					canTerminate, err := action.allowsRemoval(ctx, access, record, action.policy.Archive, false)
					if err != nil {
						return nil, err
					}
					if canTerminate {
						actions = append(actions, workitemmodel.RecordCapabilityTerminate)
					}
				}
			} else {
				moved, err := isRecordMovedSourceTx(ctx, access.tx, access.actor.TenantID(), access.projectID, record.ID)
				if err != nil {
					return nil, err
				}
				if !moved {
					canResume, err := action.allows(ctx, access, record, action.policy.Restore, false)
					if err != nil {
						return nil, err
					}
					if canResume {
						actions = append(actions, workitemmodel.RecordCapabilityResume)
					}
				}
			}
			canFreeze, err := action.allows(ctx, access, record, action.policy.Update, false)
			if err != nil {
				return nil, err
			}
			if canFreeze {
				if record.Freeze == nil {
					actions = append(actions, workitemmodel.RecordCapabilityFreeze)
				} else {
					actions = append(actions, workitemmodel.RecordCapabilityUnfreeze)
				}
			}
		}
	}
	allowed, err = action.allowsRemoval(ctx, access, record, action.policy.Delete, false)
	if allowed {
		actions = append(actions, workitemmodel.RecordCapabilityDelete)
	}
	return actions, err
}

func (action recordActionAccess) allows(ctx context.Context, access recordAccess, record workitembiz.Record, rule *configmodel.WorkItemActionRule, lockGroups bool) (bool, error) {
	return action.allowsAction(ctx, access, record, rule, lockGroups, false)
}

func (action recordActionAccess) allowsAction(ctx context.Context, access recordAccess, record workitembiz.Record, rule *configmodel.WorkItemActionRule, lockGroups, viewerGroups bool) (bool, error) {
	return action.allowsActionWithGroups(access, record, rule, viewerGroups, func(groups []string) (bool, error) {
		if access.checking != nil && access.checking.importMembers != nil && !access.writing && !lockGroups {
			return access.matchesGroups(ctx, groups, false)
		}
		return matchesPermissionGroup(ctx, access.tx, access.actor, access.projectID, "", groups, lockGroups)
	})
}

func (action recordActionAccess) allowsActionWithGroups(access recordAccess, record workitembiz.Record, rule *configmodel.WorkItemActionRule, viewerGroups bool, matchGroups func([]string) (bool, error)) (bool, error) {
	if access.admin || rule == nil {
		return true, nil
	}
	if access.actor.IsApplication() {
		return rule.Applications, nil
	}
	memberID := access.actor.MemberID()
	if memberID == "" {
		return false, nil
	}
	if (rule.ProjectEditors && access.projectEditor) || (rule.Creator && action.creatorMemberID == memberID) ||
		(rule.Assignees && slices.Contains(record.AssigneeIDs, memberID)) ||
		slices.ContainsFunc(rule.RoleIDs, func(roleID string) bool { return slices.Contains(record.RoleAssignments[roleID], memberID) }) {
		return true, nil
	}
	if !access.projectEditor && !viewerGroups {
		return false, nil
	}
	return matchGroups(rule.GroupIDs)
}
