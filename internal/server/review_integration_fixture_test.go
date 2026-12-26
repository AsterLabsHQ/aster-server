package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

const unmatchedWorkItemRevision workitemmodel.WorkItemRevision = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"

func reviewTestActor(t *testing.T, actor testworld.Actor) reviewmodel.Actor {
	t.Helper()
	subject := identityTestSubject(t, actor)
	bearer, _ := actor.InstallationBearer()
	return reviewmodel.Actor{Subject: subject, Bearer: bearer, RequestID: actor.RequestID}
}

func testSubscriptionActor(t *testing.T, actor testworld.Actor) openplatformbiz.EventActor {
	t.Helper()
	subject := identityTestSubject(t, actor)
	bearer, _ := actor.InstallationBearer()
	return openplatformbiz.EventActor{Subject: subject, Bearer: bearer}
}

func issueReviewSubscriber(t *testing.T, platform *openplatform.Service, credential openplatformbiz.ApplicationInstallationCredential, scopes []string) testworld.Actor {
	t.Helper()
	ctx := t.Context()
	token, err := platform.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, scopes)
	must(t, err)
	bearer, err := platform.ResolveApplicationToken(ctx, token.AccessToken)
	must(t, err)
	return testworld.ObserveActor(bearer.Subject(), bearer, "event-subscription-integration")
}

func createAPITestProjectInOwnSpace(t *testing.T, world *projectfixture.World, owner testworld.Actor, input configmodel.CreateProjectInput) (definitionmodel.Project, error) {
	t.Helper()
	ctx := t.Context()
	actor := definitionActorForAPITest(t, owner)
	space, err := world.Definition.CreateSpace(ctx, actor, input.Name)
	if err != nil {
		return definitionmodel.Project{}, err
	}
	input.SpaceID = space.ID
	return world.Definition.CreateProject(ctx, actor, input)
}

func editAPITestProjectDefinition(t *testing.T, world *projectfixture.World, owner testworld.Actor, projectID string, edit func(*configmodel.ProjectDefinition)) (configmodel.ProjectConfig, error) {
	t.Helper()
	actor := definitionActorForAPITest(t, owner)
	draft, err := world.Definition.ProjectDefinitionDraft(t.Context(), actor, projectID)
	if err != nil {
		return configmodel.ProjectConfig{}, err
	}
	edit(&draft.Configuration)
	return publishAPITestDefinition(t.Context(), world.Definition, actor, projectID, draft.Configuration)
}

func requireNodeState(t *testing.T, flow configmodel.RecordNodeFlow, nodeID, expected string) configmodel.RecordNode {
	t.Helper()
	index := slices.IndexFunc(flow.Nodes, func(item configmodel.RecordNode) bool { return item.NodeID == nodeID })
	if index < 0 || flow.Nodes[index].State != expected {
		t.Fatalf("expected node %s to be %s, got %+v", nodeID, expected, flow.Nodes)
	}
	return flow.Nodes[index]
}

func requireNodeAttempt(t *testing.T, flow configmodel.RecordNodeFlow, nodeID string, attempt int) configmodel.RecordNodeAttempt {
	t.Helper()
	index := slices.IndexFunc(flow.Attempts, func(item configmodel.RecordNodeAttempt) bool {
		return item.NodeID == nodeID && item.Attempt == attempt
	})
	if index < 0 {
		t.Fatalf("expected attempt %d of node %s, got %+v", attempt, nodeID, flow.Attempts)
	}
	return flow.Attempts[index]
}

func decodeReviewNodeFlow(raw json.RawMessage, err error) (configmodel.RecordNodeFlow, error) {
	if err != nil {
		return configmodel.RecordNodeFlow{}, err
	}
	var flow configmodel.RecordNodeFlow
	return flow, json.Unmarshal(raw, &flow)
}

func currentWorkItemRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) workitemmodel.WorkItemRevision {
	t.Helper()
	item, err := world.WorkItems.Record(t.Context(), workItemActorForAPITest(t, actor), projectID, recordID)
	must(t, err)
	if !item.WorkItemRevision.Valid() {
		t.Fatalf("work item %s has no valid revision", recordID)
	}
	return item.WorkItemRevision
}

func lifecycleFixtureRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) workitemmodel.WorkItemRevision {
	t.Helper()
	if actor.IsApplication() {
		return unmatchedWorkItemRevision
	}
	subject := workItemActorForAPITest(t, actor)
	item, err := world.WorkItems.Record(t.Context(), subject, projectID, recordID)
	if err == nil {
		if !item.WorkItemRevision.Valid() {
			t.Fatalf("active work item %s has no valid revision", recordID)
		}
		return item.WorkItemRevision
	}
	if public, ok := errs.As(err); !ok || public.Status < 400 || public.Status >= 500 {
		t.Fatal(err)
	}
	var cursor string
	for {
		page, err := world.WorkItems.ArchivedRecords(t.Context(), subject, projectID, workitemmodel.RecordPageQuery{Cursor: cursor})
		if err != nil {
			if public, ok := errs.As(err); !ok || public.Status < 400 || public.Status >= 500 {
				t.Fatal(err)
			}
			return unmatchedWorkItemRevision
		}
		for _, item := range page.Items {
			if item.ID == recordID {
				if !item.WorkItemRevision.Valid() {
					t.Fatalf("archived work item %s has no valid revision", recordID)
				}
				return item.WorkItemRevision
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			return unmatchedWorkItemRevision
		}
	}
}

func recycleFixtureRevision(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string) workitemmodel.WorkItemRevision {
	t.Helper()
	subject := workItemActorForAPITest(t, actor)
	var cursor string
	for {
		page, err := world.WorkItems.RecordRecycleBin(t.Context(), subject, projectID, workitemmodel.RecordPageQuery{Cursor: cursor})
		if err != nil {
			if public, ok := errs.As(err); !ok || public.Status < 400 || public.Status >= 500 {
				t.Fatal(err)
			}
			return unmatchedWorkItemRevision
		}
		for _, item := range page.Items {
			if item.ID == recordID {
				return item.Revision
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			return unmatchedWorkItemRevision
		}
	}
}

func requireStatus(t *testing.T, err error, status int) {
	t.Helper()
	public, ok := errs.As(err)
	if !ok || public.Status != status {
		t.Fatalf("expected domain error with status %d, got %v", status, err)
	}
}

// requireFieldError also checks which fields the error names.
func requireFieldError(t *testing.T, err error, code string, fieldIDs ...string) {
	t.Helper()
	requireDomainError(t, err, http.StatusBadRequest, code)
	public, _ := errs.As(err)
	var want any
	if len(fieldIDs) > 0 {
		want = map[string]any{"fieldIds": fieldIDs}
	}
	if !reflect.DeepEqual(public.Details, want) {
		t.Fatalf("%s has the details %v, want %v", code, public.Details, want)
	}
}

func requireDomainError(t *testing.T, err error, status int, code string) {
	t.Helper()
	public, ok := errs.As(err)
	if !ok || public.Status != status || public.Code != code {
		t.Fatalf("wanted %s (%d), got %v", code, status, err)
	}
}
