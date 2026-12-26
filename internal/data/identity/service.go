// Package identity owns tenant membership, accounts, and member credentials.
package identity

import (
	"context"
	"database/sql"
	"net"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// ProjectMemberDeactivation cleans up project-owned state while the identity
// transaction holds the affected project lock.
type ProjectMemberDeactivation func(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, memberID string) error

// InvitationRoles is the part of an invitation that the project service owns.
// It checks that an inviter may assign a space or project role now, and keeps
// the roles of an accepted invitation until its job grants them.
type InvitationRoles interface {
	AuthorizeInvitationRoleGrantTx(ctx context.Context, tx *sql.Tx, actor authz.Subject, grant identitybiz.InvitationRoleGrant) error
	QueueInvitationRolesTx(ctx context.Context, tx *sql.Tx, roles identitybiz.AcceptedInvitationRoles) error
}

type Option func(*Service)

func WithProjectMemberDeactivation(cleanup ProjectMemberDeactivation) Option {
	return func(service *Service) { service.deactivateProjectMember = cleanup }
}

func WithInvitationRoles(roles InvitationRoles) Option {
	return func(service *Service) { service.invitationRoles = roles }
}

// WithTXTResolver overrides the default net.Resolver used for domain verification.
func WithTXTResolver(resolver identitybiz.TXTResolver) Option {
	return func(service *Service) { service.dns = resolver }
}

// Service manages identity operations and their transaction boundaries.
type Service struct {
	tx                      *platformdb.TxManager
	deactivateProjectMember ProjectMemberDeactivation
	invitationRoles         InvitationRoles
	secrets                 *Secrets
	oidc                    *OIDCClient
	dns                     identitybiz.TXTResolver
}

func NewService(tx *platformdb.TxManager, options ...Option) *Service {
	service := &Service{tx: tx, dns: net.DefaultResolver}
	for _, option := range options {
		option(service)
	}
	return service
}
