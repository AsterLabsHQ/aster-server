package workitem

import (
	"context"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func atFields(err error, ids ...string) error {
	return workitemmodel.WithFieldIssue(err, ids...)
}

// describeFieldError puts the rejected fields that the caller can read into the
// details of the error, so that a client can mark them. The fields of a form
// also have the read rules of its pinned definition.
func (access recordAccess) describeFieldError(ctx context.Context, record workitembiz.Record, form *configmodel.RecordTransitionForm, err error) error {
	var issue workitemmodel.FieldIssue
	domain, ok := errs.As(err)
	if !ok || !errors.As(err, &issue) {
		return err
	}
	policies, policyErr := access.fieldPoliciesFor(ctx, record.TypeID, issue.IDs)
	if policyErr != nil {
		return policyErr
	}
	grants := make(map[string][]recordFieldGrant, len(issue.IDs))
	for id, policy := range policies {
		grants[id] = append(grants[id], policy.read)
	}
	if form != nil {
		for _, field := range form.Fields {
			grants[field.ID] = append(grants[field.ID], fieldDefinitionAccess(field).read)
		}
	}
	var visible []string
	for _, id := range issue.IDs {
		readable := access.admin || len(grants[id]) > 0
		for _, grant := range grants[id] {
			allowed, accessErr := access.allowsRecordField(ctx, record, grant, false)
			if accessErr != nil {
				return accessErr
			}
			readable = readable && allowed
		}
		if readable {
			visible = append(visible, id)
		}
	}
	if len(visible) == 0 {
		return err
	}
	return domain.WithDetails(map[string]any{"fieldIds": visible})
}
