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
	eventwriter "github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// LookupSet omits the tenant member deactivation command and its project cleanup.
var LookupSet = wire.NewSet(
	NewLookupService,
	wire.Bind(new(definition.SpacePermissionGroupMutations), new(*identity.Service)),
	wire.Bind(new(identitybiz.TenantLookup), new(*identity.Service)),
	wire.Bind(new(workflow.Identity), new(*identity.Service)),
)

var ProviderSet = wire.NewSet(
	NewProjectMemberCleanup, NewIdentityRepo,
	wire.Bind(new(identitybiz.Repo), new(*identity.Service)),
	wire.Bind(new(definition.SpacePermissionGroupMutations), new(*identity.Service)),
	wire.Bind(new(identitybiz.TenantLookup), new(*identity.Service)),
	wire.Bind(new(workflow.Identity), new(*identity.Service)),
)

func NewLookupService(tx *platformdb.TxManager) *identity.Service {
	return identity.NewService(tx)
}

func NewProjectMemberCleanup(hooks crossspacetx.Hooks) definition.ProjectMemberWorkItemCleanup {
	return definitionProjectMemberCleanup{events: eventwriter.NewWriter(hooks, projectevents.New(notification.ProjectEventWriter()))}
}

func NewIdentityRepo(tx *platformdb.TxManager, cleanup definition.ProjectMemberWorkItemCleanup) *identity.Service {
	deactivate := func(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, projectID, memberID string) error {
		return definition.ApplyProjectMemberDeactivation(ctx, tx, cleanup, subject, requestID, projectID, memberID)
	}
	return identity.NewService(tx, identity.WithProjectMemberDeactivation(deactivate))
}

func memberCleanupActor(actor definitionbiz.Actor) workitemmodel.Actor {
	return workitemmodel.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
}

type definitionProjectMemberCleanup struct {
	events workitemtx.ProjectEventWriter
}

func (c definitionProjectMemberCleanup) ClearInactiveMemberAssignments(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	return workitemdata.ClearInactiveMemberAssignmentsTx(ctx, tx, c.events, memberCleanupActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) ClearMemberRecordRoles(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	return workitemdata.ClearMemberRecordRolesTx(ctx, tx, c.events, memberCleanupActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) ClearMemberNodeAssignees(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	return workitemdata.ClearMemberNodeAssigneesTx(ctx, tx, c.events, memberCleanupActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) InvalidateMemberNodeVotes(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	ctx = notificationtx.WithWriter(ctx, notification.MemberCleanupWriter())
	return workitemdata.InvalidateMemberNodeVotesTx(ctx, tx, c.events, planningdata.NodeStartWriter(), memberCleanupActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) ClearProjectRoleDefaultMember(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	return workitemdata.ClearProjectRoleDefaultMemberTx(ctx, tx, tenantID, projectID, memberID)
}
