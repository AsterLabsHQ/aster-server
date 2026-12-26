package workitem

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// DelegatedCaller keeps both identities bound to the authenticated attempt.
type DelegatedCaller struct {
	agent.RunScope
}

func (c DelegatedCaller) Members() (authz.Subject, authz.Subject, error) {
	if c.Subject.Kind() != authz.AgentDelegated {
		return authz.Subject{}, authz.Subject{}, authz.ErrSubjectNotAllowed
	}
	tenant := c.Subject.TenantID()
	executor, err := authz.NewMemberSubject(tenant, c.Subject.MemberID())
	if err != nil {
		return authz.Subject{}, authz.Subject{}, err
	}
	human, err := authz.NewMemberSubject(tenant, c.Subject.RepresentedMemberID())
	return executor, human, err
}

type DelegatedSearch struct {
	Search, DisplayCode string
	Cursor              string
	Limit               int
}

type DelegatedRecord struct {
	Item         workitemmodel.Record
	Fields       []workitemmodel.RecordFormField
	Comments     []workitemmodel.RecordComment
	MoreComments bool
}

// DelegatedReader excludes saved views, arbitrary filters and cross-project reads.
type DelegatedReader interface {
	SearchAsAgent(ctx context.Context, caller DelegatedCaller, input DelegatedSearch) (RecordQueryPage, error)
	RecordAsAgent(ctx context.Context, caller DelegatedCaller, recordID string, commentLimit int) (DelegatedRecord, error)
}
