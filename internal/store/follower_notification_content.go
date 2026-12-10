package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/definitionkit/configengine"
)

// NotificationRecycleLinkVisibleTx reuses workitem recycle admission.
func NotificationRecycleLinkVisibleTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID, role string) (bool, error) {
	actor := Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
	access := newRecordAccess(tx, actor, projectID)
	access.admin, access.projectEditor = role == "admin", role == "editor"
	return followerRecycleLinkVisible(ctx, access, recordID)
}

// NotificationNodeLinkVisibleTx reuses live workitem node visibility rules.
func NotificationNodeLinkVisibleTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID, role string, raw json.RawMessage) (bool, error) {
	actor := Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
	access := newRecordAccess(tx, actor, projectID)
	access.admin, access.projectEditor = role == "admin", role == "editor"
	var node ProjectWorkflowNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return false, err
	}
	return memberNotificationNodeLinkVisible(ctx, access, recordID, node)
}

func followerRecycleLinkVisible(ctx context.Context, access recordAccess, recordID string) (bool, error) {
	if access.admin || !access.projectEditor {
		return access.admin, nil
	}
	if err := access.checkRecordVisibility(ctx, recordID, authzsql.Deleted); err != nil {
		var denied *Error
		if errors.As(err, &denied) && (denied.Status == 403 || denied.Status == 404) {
			return false, nil
		}
		return false, err
	}
	record, err := scanRecord(access.tx.QueryRowContext(ctx, recordQuery+`
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3) AND `+authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Deleted),
		access.actor.TenantID, access.projectID, recordID))
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	action, err := access.loadRecordActionAccess(ctx, record.ID)
	if err != nil {
		return false, err
	}
	if action.policy.Recover == nil {
		return false, nil
	}
	err = action.require(ctx, access, record, action.policy.Recover, access.writing)
	var denied *Error
	if errors.As(err, &denied) && (denied.Status == 403 || denied.Status == 404) {
		return false, nil
	}
	return err == nil, err
}

func memberNotificationNodeLinkVisible(ctx context.Context, access recordAccess, recordID string, node ProjectWorkflowNode) (bool, error) {
	if !node.Restricted || access.admin {
		return true, nil
	}
	if !access.projectEditor {
		return false, nil
	}
	record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
	if err != nil {
		return false, err
	}
	manages, err := canManageRestrictedRecordNode(ctx, access, record)
	if err != nil || manages {
		return manages, err
	}
	var explicit []string
	if configengine.EffectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked {
		sets, err := loadRecordNodeAssigneeSets(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
		if err != nil {
			return false, err
		}
		explicit = sets[node.ID]
	}
	assignees, _, err := resolveRecordNodeAssignees(ctx, access.tx, access.actor.TenantID, access.projectID,
		recordID, record.RoleAssignments, node, explicit)
	return assignees[access.actor.MemberID], err
}
