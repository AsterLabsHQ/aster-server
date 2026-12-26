package project

import (
	"context"
	"database/sql"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	eventwriter "github.com/AsterLabsHQ/aster-server/internal/data/assembly/events"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
)

// Project removal can withdraw agent assignments, notify followers and
// synchronize changed roles and node assignees across spaces.
func NewProjectMemberCleanup(hooks crossspacetx.Hooks, base definition.ProjectMemberDeactivationCleanup) definition.ProjectMemberWorkItemCleanup {
	return projectMemberCleanup{
		ProjectMemberDeactivationCleanup: base,
		events:                           eventwriter.NewWriter(hooks, projectevents.New(notification.MemberCleanupWriter())),
	}
}

type projectMemberCleanup struct {
	definition.ProjectMemberDeactivationCleanup
	events workitemtx.ProjectEventWriter
}

func (c projectMemberCleanup) ClearInactiveMemberAssignments(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	return workitemdata.ClearInactiveMemberAssignmentsTx(ctx, tx, c.events, definitionWorkItemActor(actor), projectID, memberID)
}

func (c projectMemberCleanup) ClearMemberRecordRoles(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	return workitemdata.ClearMemberRecordRolesTx(ctx, tx, c.events, definitionWorkItemActor(actor), projectID, memberID)
}

func (c projectMemberCleanup) ClearMemberNodeAssignees(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	return workitemdata.ClearMemberNodeAssigneesTx(ctx, tx, c.events, definitionWorkItemActor(actor), projectID, memberID)
}

func (projectMemberCleanup) ClearMemberCommentReactions(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	return workitemdata.ClearMemberCommentReactionsTx(ctx, tx, tenantID, projectID, memberID)
}
