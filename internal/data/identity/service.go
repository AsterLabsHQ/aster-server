// Package identity owns tenant membership, accounts, and member credentials.
package identity

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// ProjectMemberDeactivation cleans up project-owned state while the identity
// transaction holds the affected project lock.
type ProjectMemberDeactivation func(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, memberID string) error

// InvitationRoleAuthorizer verifies that an inviter may currently assign
// a requested space or project role under the project service's rules.
type InvitationRoleAuthorizer interface {
	AuthorizeInvitationRoleGrantTx(ctx context.Context, tx *sql.Tx, actor authz.Subject, grant identitybiz.InvitationRoleGrant) error
}

type Option func(*Service)

func WithProjectMemberDeactivation(cleanup ProjectMemberDeactivation) Option {
	return func(service *Service) { service.deactivateProjectMember = cleanup }
}

func WithInvitationRoleAuthorizer(authorizer InvitationRoleAuthorizer) Option {
	return func(service *Service) { service.roleAuthorizer = authorizer }
}

// Service manages identity operations and their transaction boundaries.
type Service struct {
	tx                      *platformdb.TxManager
	deactivateProjectMember ProjectMemberDeactivation
	roleAuthorizer          InvitationRoleAuthorizer
	secrets                 *Secrets
	oidc                    *OIDCClient
}

func NewService(tx *platformdb.TxManager, options ...Option) *Service {
	service := &Service{tx: tx}
	for _, option := range options {
		option(service)
	}
	return service
}
