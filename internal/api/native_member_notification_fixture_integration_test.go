package api_test

import (
	"testing"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/projectfixture"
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

func notificationCrossSpaceActor(actor testworld.Actor) crossspacecontract.Actor {
	return crossspacecontract.Actor{TenantID: actor.TenantID, MemberID: actor.MemberID, RequestID: actor.RequestID}
}

func notificationPlanActivityRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, rootID, activityID string) planning.PlanActivityRevision {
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
