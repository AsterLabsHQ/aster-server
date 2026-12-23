package workitem

import (
	"context"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

// fieldIssue names the fields that a value check rejected. It stays the hidden
// cause of the error until describeFieldError knows which of them the caller
// can read.
type fieldIssue struct{ ids []string }

func (issue fieldIssue) Error() string { return "rejected field values" }

func atFields(err error, ids ...string) error {
	domain, ok := errs.As(err)
	if !ok || len(ids) == 0 {
		return err
	}
	return domain.WithCause(fieldIssue{ids})
}

// describeFieldError puts the rejected fields that the caller can read into the
// details of the error, so that a client can mark them. The fields of a form
// also have the read rules of its pinned definition.
func (access recordAccess) describeFieldError(ctx context.Context, record workitembiz.Record, form *configmodel.RecordTransitionForm, err error) error {
	var issue fieldIssue
	domain, ok := errs.As(err)
	if !ok || !errors.As(err, &issue) {
		return err
	}
	policies, policyErr := access.fieldPoliciesFor(ctx, record.TypeID, issue.ids)
	if policyErr != nil {
		return policyErr
	}
	grants := make(map[string][]recordFieldGrant, len(issue.ids))
	for id, policy := range policies {
		grants[id] = append(grants[id], policy.read)
	}
	if form != nil {
		for _, field := range form.Fields {
			grants[field.ID] = append(grants[field.ID], fieldDefinitionAccess(field).read)
		}
	}
	var visible []string
	for _, id := range issue.ids {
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
