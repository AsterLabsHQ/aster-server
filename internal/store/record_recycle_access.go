package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/authzsql"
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
var recordRecoveryGrantSQL = `EXISTS (
	SELECT 1 FROM entity_types kind
	CROSS JOIN LATERAL (SELECT kind.action_policy->'recover' AS rule) policy
	WHERE (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
	AND jsonb_typeof(policy.rule)='object'
	AND ` + recordMemberActionGrantWithGroupsSQL("r", authzsql.RuleColumn(authzsql.Table("policy"), "rule"), "$6", "true", `(policy.rule->'groupIds') ?| $8::text[]`) + `)`

func loadRecordRecycleAccess(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, write bool) (recordAccess, int64, error) {
	_, revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, write)
	if err != nil {
		return recordAccess{}, 0, err
	}
	access := recordAccess{tx: tx, actor: actor, projectID: projectID, admin: role == "admin", projectEditor: role == "editor", writing: write}
	if err := access.requireRecordRecycleRole(); err != nil {
		return recordAccess{}, 0, err
	}
	if revision == 0 && write {
		return recordAccess{}, 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	return access, revision, nil
}

// Recycle admission depends only on the caller's project role.
// Read and mutation callers still check the named record's current action rule.
func (access recordAccess) requireRecordRecycleRole() error {
	if access.admin || access.projectEditor {
		return nil
	}
	return &Error{Code: "project_admin_required", Message: "需要项目管理员权限", Status: 403}
}

func (access recordAccess) loadRecordRecycleTarget(ctx context.Context, recordID string, deleted bool) (Record, error) {
	if !deleted {
		return access.loadLifecycleRecord(ctx, recordID)
	}
	if !access.admin {
		var err error
		if access.writing {
			err = access.requireWritableRecordVisibility(ctx, recordID, authzsql.Deleted)
		} else {
			err = access.checkRecordVisibility(ctx, recordID, authzsql.Deleted)
		}
		if err != nil {
			return Record{}, err
		}
	}
	record, err := scanRecord(access.tx.QueryRowContext(ctx, recordQuery+`
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted), access.actor.TenantID, access.projectID, recordID))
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
	if err := access.requireRecordRecycleAction(ctx, record, action, true); err != nil {
		return err
	}
	return access.requireRecordLifecycleTopology(ctx, record, action)
}

// A member delegated the command may have no authority on the other endpoint.
func (access recordAccess) recycleDependencyError(err error, code, message string) error {
	var domain *Error
	if !access.admin && errors.As(err, &domain) && domain.Status == 409 {
		return conflict(code, message)
	}
	return err
}
