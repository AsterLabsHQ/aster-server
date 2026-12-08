package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestRecordAuthorizationRejectsMixedAndUnverifiedSubjectsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	member := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, member, store.CreateProjectInput{Name: "Direct record authorization"})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, member, project.ID, sampleProjectDefinition())
	must(t, err)
	record, err := createRecordForTest(repo, ctx, member, project.ID, store.CreateRecordInput{TypeID: "bug", Title: "Readable work item"}, "")
	must(t, err)

	scopes := []string{store.ApplicationScopeWorkItemsRead}
	credential := installLinkTestApplication(t, repo, member, project, "Record reader", "viewer", scopes)
	installation := issueEventTestPrincipal(t, repo, credential, scopes)
	for _, actor := range []store.Principal{member, installation} {
		actual, err := readWorkItemRecord(repo, ctx, actor, project.ID, record.ID)
		must(t, err)
		if actual.ID != record.ID {
			t.Fatalf("unexpected record: %s", actual.ID)
		}
		for _, projectID := range []string{"", " " + project.ID} {
			_, err := readWorkItemRecord(repo, ctx, actor, projectID, record.ID)
			requireDomainError(t, err, http.StatusNotFound, "project_not_found")
		}
	}

	mixed := installation
	mixed.MemberID = member.MemberID
	unverified := store.Principal{TenantID: installation.TenantID, AppID: installation.AppID, InstallationID: installation.InstallationID}
	incomplete := installation
	incomplete.InstallationID = ""
	for _, actor := range []store.Principal{mixed, unverified, incomplete} {
		_, err := readWorkItemRecord(repo, ctx, actor, project.ID, record.ID)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	}
	_, err = readWorkItemRecord(repo, ctx, store.Principal{TenantID: member.TenantID}, project.ID, record.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
}
