package workitem

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

// ReadDetailTx projects the same fields and editability as the member's detail form.
func ReadDetailTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID string) (workitemmodel.Record, []workitemmodel.RecordFormField, error) {
	actor := workitemmodel.Actor{Subject: subject}
	access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
	if err != nil {
		return workitemmodel.Record{}, nil, err
	}
	if err := access.requireRecordVisibility(ctx, recordID, true); err != nil {
		return workitemmodel.Record{}, nil, err
	}
	record, err := findFullRecord(ctx, tx, actor.TenantID(), projectID, recordID)
	if err != nil {
		return workitemmodel.Record{}, nil, err
	}
	canEdit := (access.admin || access.projectEditor) && record.Termination == nil && record.Freeze == nil
	if canEdit {
		action, err := access.loadRecordActionAccess(ctx, recordID)
		if err != nil {
			return workitemmodel.Record{}, nil, err
		}
		canEdit, err = action.allows(ctx, access, record, action.policy.Update, false)
		if err != nil {
			return workitemmodel.Record{}, nil, err
		}
	}
	form, err := projectRecordForm(ctx, access, record, revision, false, canEdit)
	if err != nil {
		return workitemmodel.Record{}, nil, err
	}
	record, err = access.projectRecord(ctx, record)
	if err != nil {
		return workitemmodel.Record{}, nil, err
	}
	record.WorkItemRevision, err = access.workItemRevision(ctx, recordID, authzsql.Active)
	if err != nil {
		return workitemmodel.Record{}, nil, err
	}
	return record, form.Fields, nil
}
