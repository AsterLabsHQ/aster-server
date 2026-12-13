package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

type crossSpaceNodeSyncHTTPTestStore struct {
	crossSpaceTestService
	actor authz.Subject
	path  [3]string
	grant crossspacemodel.CrossSpaceNodeSyncGrantInput
	rules crossspacemodel.CrossSpaceNodeSyncRulesInput
}

func (s *crossSpaceNodeSyncHTTPTestStore) ListCrossSpaceNodeSync(_ context.Context, actor authz.Subject, _ string, spaceID, relationID string) ([]crossspacemodel.CrossSpaceNodeSyncDirection, error) {
	s.actor, s.path = actor, [3]string{spaceID, relationID}
	return []crossspacemodel.CrossSpaceNodeSyncDirection{
		{Direction: crossspacemodel.CrossSpaceSyncSourceToTarget},
		{Direction: crossspacemodel.CrossSpaceSyncTargetToSource},
	}, nil
}

func (s *crossSpaceNodeSyncHTTPTestStore) SetCrossSpaceNodeSyncGrant(_ context.Context, actor authz.Subject, _ string, spaceID, relationID, direction string, input crossspacemodel.CrossSpaceNodeSyncGrantInput) (crossspacemodel.CrossSpaceNodeSyncDirection, error) {
	s.actor, s.path, s.grant = actor, [3]string{spaceID, relationID, direction}, input
	return crossspacemodel.CrossSpaceNodeSyncDirection{Direction: direction}, nil
}

func (s *crossSpaceNodeSyncHTTPTestStore) SetCrossSpaceNodeSyncRules(_ context.Context, actor authz.Subject, _ string, spaceID, relationID, direction string, input crossspacemodel.CrossSpaceNodeSyncRulesInput) (crossspacemodel.CrossSpaceNodeSyncDirection, error) {
	s.actor, s.path, s.rules = actor, [3]string{spaceID, relationID, direction}, input
	return crossspacemodel.CrossSpaceNodeSyncDirection{Direction: direction}, nil
}

func TestCrossSpaceNodeSyncTransport(t *testing.T) {
	const root = "/open/v1/spaces/space-a/cross-space-relations/relationship/sync"
	const grantPath = root + "/source_to_target/node-grant"
	const rulePath = root + "/source_to_target/node-rules"
	const rulePrefix = `{"expectedRevision":1,"expectedGrantRevision":2,"expectedDefinitionRevision":4,"enabled":true,"rules":[`

	repo := &crossSpaceNodeSyncHTTPTestStore{}
	server := testServer(t, repo)
	invalid := []struct{ path, body string }{
		{grantPath, `{"expectedRevision":0,"enabled":true,"nodes":[{"workflowId":"flow","nodeId":"review","includeSchedule":false}]}`},
		{grantPath, `{"expectedRevision":0,"expectedDefinitionRevision":1,"enabled":true,"nodes":[{"workflowId":"flow","nodeId":"review"}]}`},
		{grantPath, `{"expectedRevision":0,"expectedDefinitionRevision":1,"enabled":true,"nodes":[{"workflowId":"flow","nodeId":"review","includeSchedule":null}]}`},
		{grantPath, `{"expectedRevision":0,"expectedDefinitionRevision":1,"enabled":true,"nodes":[null]}`},
		{rulePath, `{"expectedRevision":0,"enabled":false}`},
		{rulePath, rulePrefix + `{"name":"Review","source":{"workflowId":"flow","nodeId":"review"},"target":{"workflowId":"flow"},"mode":"assignees"}]}`},
		{rulePath, rulePrefix + `{"name":"Review","source":{"workflowId":"flow","nodeId":"review"},"target":{"workflowId":"flow","nodeId":"ship"},"targetRoleId":"","mode":"assignees"}]}`},
		{rulePath, rulePrefix + `{"name":"Review","source":{"workflowId":"flow","nodeId":"review","nodeId":"ship"},"target":{"workflowId":"flow","nodeId":"ship"},"mode":"assignees"}]}`},
		{rulePath, rulePrefix + `{"name":"Review","source":{"workflowId":"flow","nodeId":"review"},"target":{"workflowId":"flow","nodeId":"ship","status":"done"},"mode":"assignees"}]}`},
	}
	for _, item := range invalid {
		result := serveBusinessLineRequest(server, http.MethodPut, item.path, testToken, item.body)
		if result.Code != http.StatusBadRequest || repo.path != [3]string{} {
			t.Fatalf("invalid node synchronization reached storage: %d %s", result.Code, result.Body)
		}
	}

	result := serveBusinessLineRequest(server, http.MethodGet, root+"/nodes", testToken, "")
	if result.Code != http.StatusOK || !strings.Contains(result.Body.String(), `"items"`) ||
		repo.path != [3]string{"space-a", "relationship"} {
		t.Fatalf("list returned %d %s with unexpected scope %v", result.Code, result.Body, repo.path)
	}
	result = serveBusinessLineRequest(server, http.MethodPut, grantPath, testToken,
		`{"expectedRevision":3,"expectedDefinitionRevision":4,"enabled":true,"nodes":[{"workflowId":"flow","nodeId":"review","includeSchedule":false}]}`)
	if result.Code != http.StatusOK || repo.path != [3]string{"space-a", "relationship", "source_to_target"} ||
		repo.grant.ExpectedRevision != 3 || repo.grant.ExpectedDefinitionRevision != 4 ||
		!repo.grant.Enabled || len(repo.grant.Nodes) != 1 || repo.grant.Nodes[0].IncludeSchedule {
		t.Fatalf("grant returned %d %s with unexpected input %+v", result.Code, result.Body, repo.grant)
	}
	result = serveBusinessLineRequest(server, http.MethodPut, rulePath, testToken,
		rulePrefix+`{"name":"Review","source":{"workflowId":"flow","nodeId":"review"},"target":{"workflowId":"delivery","nodeId":"ship"},"targetRoleId":"lead","mode":"assignees_and_schedule"}]}`)
	if result.Code != http.StatusOK || len(repo.rules.Rules) != 1 || repo.rules.ExpectedRevision != 1 ||
		repo.rules.ExpectedGrantRevision != 2 || repo.rules.ExpectedDefinitionRevision != 4 || repo.rules.Rules[0].TargetRoleID != "lead" ||
		repo.rules.Rules[0].Mode != "assignees_and_schedule" || repo.actor.TenantID() != "tenant" || repo.actor.MemberID() != "member" {
		t.Fatalf("rules returned %d %s with unexpected input %+v", result.Code, result.Body, repo.rules)
	}
}
