// Package membership wires tenant lookup and transactional member deactivation.
package membership

import (
	"context"
	"database/sql"

	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/biz/workflow"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// LookupSet omits the tenant member deactivation command and its project cleanup.
var LookupSet = wire.NewSet(
	NewLookupService,
	wire.Bind(new(definition.SpacePermissionGroupMutations), new(*identity.Service)),
	wire.Bind(new(identitybiz.TenantLookup), new(*identity.Service)),
)

// Workflow jobs need member cleanup without sign-in or invitation issuance.
var WorkerSet = wire.NewSet(
	NewDeactivationCleanup, NewWorkerIdentity,
	wire.Bind(new(definition.SpacePermissionGroupMutations), new(*identity.Service)),
	wire.Bind(new(workflow.Identity), new(*identity.Service)),
)

var ProviderSet = wire.NewSet(
	NewDeactivationCleanup, NewInvitationRoles, NewSecrets, NewOIDCClient, NewIdentityRepo,
	wire.Bind(new(identitybiz.Repo), new(*identity.Service)),
	wire.Bind(new(definition.SpacePermissionGroupMutations), new(*identity.Service)),
	wire.Bind(new(identitybiz.TenantLookup), new(*identity.Service)),
	wire.Bind(new(workflow.Identity), new(*identity.Service)),
)

func NewLookupService(tx *platformdb.TxManager) *identity.Service {
	return identity.NewService(tx)
}

func NewDeactivationCleanup() definition.ProjectMemberDeactivationCleanup {
	return definitionProjectMemberCleanup{}
}

func NewInvitationRoles() identity.InvitationRoles {
	return definitionInvitationRoles{}
}

// NewSecrets reads the key that protects sign-in credentials.
func NewSecrets(cfg conf.Config) (*identity.Secrets, error) {
	return identity.NewSecrets(cfg.SingleSignOn.Key.Bytes())
}

// NewOIDCClient reaches the sign-in services of organizations.
func NewOIDCClient(cfg conf.Config) *identity.OIDCClient {
	return identity.NewOIDCClient(cfg.SingleSignOn.PrivateCIDRs)
}

func withDeactivation(cleanup definition.ProjectMemberDeactivationCleanup) identity.Option {
	return identity.WithProjectMemberDeactivation(func(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, memberID string) error {
		return definition.ApplyProjectMemberDeactivation(ctx, tx, cleanup, subject, requestID, projectID, memberID)
	})
}

func NewWorkerIdentity(tx *platformdb.TxManager, cleanup definition.ProjectMemberDeactivationCleanup) *identity.Service {
	return identity.NewService(tx, withDeactivation(cleanup))
}

func NewIdentityRepo(tx *platformdb.TxManager, cleanup definition.ProjectMemberDeactivationCleanup, roles identity.InvitationRoles, secrets *identity.Secrets, client *identity.OIDCClient) *identity.Service {
	return identity.NewService(tx,
		withDeactivation(cleanup),
		identity.WithInvitationRoles(roles),
		identity.WithSecrets(secrets),
		identity.WithOIDCClient(client),
	)
}

type definitionInvitationRoles struct{}

func (definitionInvitationRoles) AuthorizeInvitationRoleGrantTx(ctx context.Context, tx *sql.Tx, actor authz.Subject, grant identitybiz.InvitationRoleGrant) error {
	return definition.AuthorizeInvitationRoleGrantTx(ctx, tx, actor, grant)
}

func (definitionInvitationRoles) QueueInvitationRolesTx(ctx context.Context, tx *sql.Tx, roles identitybiz.AcceptedInvitationRoles) error {
	return definition.QueueInvitationRolesTx(ctx, tx, roles)
}

func memberCleanupActor(actor definitionbiz.Actor) workitemmodel.Actor {
	return workitemmodel.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
}

type definitionProjectMemberCleanup struct{}

func (definitionProjectMemberCleanup) InvalidateMemberNodeVotes(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	// The only emitted event is node_confirmations_revoked. Consent notices
	// are written separately by InvalidateMemberNodeVotesTx.
	ctx = notificationtx.WithWriter(ctx, notification.NodeConsentWriter())
	return workitemdata.InvalidateMemberNodeVotesTx(ctx, tx, projectevents.AuditWriter{Policies: definition.EventPoliciesTx}, planningdata.NodeStartWriter(), memberCleanupActor(actor), projectID, memberID)
}

func (definitionProjectMemberCleanup) ClearProjectRoleDefaultMember(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	return workitemdata.ClearProjectRoleDefaultMemberTx(ctx, tx, tenantID, projectID, memberID)
}
