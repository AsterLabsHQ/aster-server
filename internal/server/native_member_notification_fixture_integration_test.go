package server_test

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func notificationSubject(actor testworld.Actor) authz.Subject {
	if !actor.IsApplication() {
		subject, _ := actor.AuthorizationSubject()
		return subject
	}
	installationID := actor.InstallationID
	if installationID == "" {
		installationID = "notification-test-installation"
	}
	installation, _ := authz.NewInstallationSubject(actor.TenantID, actor.AppID, installationID)
	if actor.MemberID == "" {
		return installation
	}
	member, _ := authz.NewMemberSubject(actor.TenantID, actor.MemberID)
	subject, _ := authz.NewDelegatedSubject(installation, member)
	return subject
}

func notificationCrossSpaceActor(actor testworld.Actor) crossspacemodel.Actor {
	return crossspacemodel.Actor{TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID}
}

func notificationPlanActivityRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, rootID, activityID string) planningbiz.PlanActivityRevision {
	t.Helper()
	proof, err := world.Planning.RecordPlanActivityRevision(t.Context(), planningActorForAPITest(t, actor), projectID, rootID, activityID)
	must(t, err)
	return proof.Revision
}

func notificationReviewIssueDefinition() configmodel.ProjectDefinition {
	config := projectfixture.ReviewElementDefinition()
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "issue", Key: "issue", Name: "Issue"})
	config.Relations = append(config.Relations, configmodel.Relation{
		ID: "tracks", Name: "Issues", ReverseName: "Review", SourceTypeID: "requirement", TargetTypeID: "issue",
	})
	node := &config.Workflows[0].NodeFlow.Nodes[0]
	node.PlanDeliverables = nil
	node.Issues = &configmodel.ProjectNodeReviewIssues{TypeID: "issue", RelationID: "tracks"}
	return config
}
