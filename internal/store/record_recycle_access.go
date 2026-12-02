package store

import (
	"context"
	"database/sql"
	"errors"
)

const (
	recordDeleteAction  = "delete"
	recordRecoverAction = "recover"
)

func isRecordRecycleAction(action string) bool {
	return action == recordDeleteAction || action == recordRecoverAction
}

// The recycle-bin query has already resolved the project editor and their
// effective groups in the same transaction. Apply the same selectors as the
// write check before applying the page limit.
const recordRecoveryGrantSQL = `EXISTS (
	SELECT 1 FROM entity_types kind
	CROSS JOIN LATERAL (SELECT kind.action_policy->'recover' AS rule) policy
	WHERE (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
	AND jsonb_typeof(policy.rule)='object'
	AND (policy.rule->'projectEditors'='true'::jsonb
		OR (policy.rule->'creator'='true'::jsonb AND r.created_by_member_id=$6)
		OR (policy.rule->'assignees'='true'::jsonb AND EXISTS (
			SELECT 1 FROM record_assignees assignment
			WHERE (assignment.tenant_id,assignment.project_id,assignment.record_id,assignment.member_id)
				=(r.tenant_id,r.project_id,r.id,$6)))
		OR EXISTS (SELECT 1 FROM record_role_assignments assignment
			WHERE (assignment.tenant_id,assignment.project_id,assignment.record_id,assignment.member_id)
				=(r.tenant_id,r.project_id,r.id,$6) AND policy.rule->'roleIds' ? assignment.role_id)
		OR policy.rule->'groupIds' ?| $8::text[]))`

func loadRecordRecycleAccess(ctx context.Context, tx *sql.Tx, actor Principal, projectID, action string, write bool) (recordAccess, int64, error) {
	_, revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, write)
	if err != nil {
		return recordAccess{}, 0, err
	}
	access := recordAccess{tx: tx, actor: actor, projectID: projectID, admin: role == "admin", projectEditor: role == "editor", writing: write}
	if err := access.requireRecordRecyclePolicy(ctx, action); err != nil {
		return recordAccess{}, 0, err
	}
	if revision == 0 && write {
		return recordAccess{}, 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	return access, revision, nil
}

func (access recordAccess) requireRecordRecyclePolicy(ctx context.Context, action string) error {
	if access.admin {
		return nil
	}
	adminRequired := &Error{Code: "project_admin_required", Message: "需要项目管理员权限", Status: 403}
	if !access.projectEditor {
		return adminRequired
	}
	var configured bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM entity_types
		WHERE (tenant_id,project_id)=($1,$2) AND jsonb_typeof(action_policy->$3::text)='object')`,
		access.actor.TenantID, access.projectID, action).Scan(&configured)
	if err == nil && !configured {
		return adminRequired
	}
	return err
}

func (access recordAccess) loadRecordRecycleTarget(ctx context.Context, recordID string, deleted bool) (Record, error) {
	if !deleted {
		return access.loadLifecycleRecord(ctx, recordID)
	}
	if !access.admin {
		var err error
		if access.writing {
			err = access.requireWritableRecordVisibility(ctx, recordID, recordLifecycleDeleted)
		} else {
			err = access.checkRecordVisibility(ctx, recordID, recordLifecycleDeleted)
		}
		if err != nil {
			return Record{}, err
		}
	}
	record, err := scanRecord(access.tx.QueryRowContext(ctx, recordQuery+`
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+recordLifecycleSQL("r", recordLifecycleDeleted), access.actor.TenantID, access.projectID, recordID))
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, invisibleRecord()
	}
	return record, err
}

func (access recordAccess) requireRecordRecycleAction(ctx context.Context, record Record, operation string, batch bool) error {
	if access.admin {
		return nil
	}
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return err
	}
	rule := action.policy.Delete
	if operation == recordRecoverAction {
		rule = action.policy.Recover
	}
	if batch {
		err = action.require(ctx, access, record, action.policy.BatchUpdate, access.writing)
	}
	if err == nil {
		if rule == nil {
			err = recordActionForbidden()
		} else {
			err = action.require(ctx, access, record, rule, access.writing)
		}
	}
	var denied *Error
	if operation == recordRecoverAction && errors.As(err, &denied) && denied.Code == "record_action_forbidden" {
		return invisibleRecord()
	}
	return err
}

func (access recordAccess) authorizeRecordRecycleReplay(ctx context.Context, recordID, action string) error {
	var deleted bool
	err := access.tx.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$3)`, access.actor.TenantID, access.projectID, recordID).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return invisibleRecord()
	}
	if err != nil {
		return err
	}
	record, err := access.loadRecordRecycleTarget(ctx, recordID, deleted)
	if err != nil {
		return err
	}
	return access.requireRecordRecycleAction(ctx, record, action, true)
}

// A member delegated the command may have no authority on the other endpoint.
func (access recordAccess) recycleDependencyError(err error, code, message string) error {
	var domain *Error
	if !access.admin && errors.As(err, &domain) && domain.Status == 409 {
		return conflict(code, message)
	}
	return err
}
