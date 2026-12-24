// Package identity owns tenant membership, accounts, and member credentials.
package identity

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// ProjectMemberDeactivation cleans up project-owned state while the identity
// transaction holds the affected project lock.
type ProjectMemberDeactivation func(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, memberID string) error

type Option func(*Service)

func WithProjectMemberDeactivation(cleanup ProjectMemberDeactivation) Option {
	return func(service *Service) { service.deactivateProjectMember = cleanup }
}

// Service manages identity operations and their transaction boundaries.
type Service struct {
	tx                      *platformdb.TxManager
	deactivateProjectMember ProjectMemberDeactivation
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
