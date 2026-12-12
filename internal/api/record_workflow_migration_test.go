package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/tools/testworld"
)

const migrationRevision = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"

type recordWorkflowMigrationTestStore struct {
	workItemTestService
	actor   testworld.Actor
	project string
	input   domainworkitem.RecordWorkflowMigrationInput
	hash    string
	calls   int
}

func (s *recordWorkflowMigrationTestStore) PreviewRecordWorkflowMigration(_ context.Context, actor domainworkitem.Actor, project string, input domainworkitem.RecordWorkflowMigrationInput) (domainworkitem.RecordWorkflowMigrationPreview, error) {
	s.actor, s.project, s.input = workItemActorPrincipal(actor), project, input
	s.calls++
	return domainworkitem.RecordWorkflowMigrationPreview{ProjectConfigRevision: input.ExpectedConfigRevision}, nil
}

func (s *recordWorkflowMigrationTestStore) ApplyRecordWorkflowMigration(_ context.Context, actor domainworkitem.Actor, project string, input domainworkitem.RecordWorkflowMigrationInput, hash string) (domainworkitem.RecordWorkflowMigrationResult, error) {
	s.actor, s.project, s.input, s.hash = workItemActorPrincipal(actor), project, input, hash
	s.calls++
	return domainworkitem.RecordWorkflowMigrationResult{Items: []domainworkitem.Record{{ID: input.Records[0].RecordID, Revision: 23, WorkItemRevision: migrationRevision}}}, nil
}

func TestRecordWorkflowMigrationRoutes(t *testing.T) {
	const route = "/open/v1/projects/target/records/workflow-migrations:"
	const data = `"expectedConfigRevision":2,"records":[{"recordId":"active","expectedRevision":"` + migrationRevision + `",` +
		`"targetWorkflowId":"v2","nodeMappings":[{"sourceNodeId":"test","targetNodeId":"review"}],` +
		`"roleMappings":[{"sourceRoleId":"tester","targetRoleId":"reviewer"}],"completeNodeIds":["prepare"]}]`
	hash := strings.Repeat("a", 64)
	repo := &recordWorkflowMigrationTestStore{}
	server := signedInTestServer(t, repo)
	for _, row := range []struct {
		operation, body, contains string
		status                    int
	}{
		{"preview", `{"expectedConfigRevision":2,"records":[null]}`, "invalid_json", 400},
		{"preview", `{` + strings.Replace(data, "targetNodeId", "TargetNodeId", 1) + `}`, "invalid_json", 400},
		{"preview", `{` + data + `,"previewHash":"` + hash + `"}`, "invalid_json", 400},
		{"preview", `{` + data + `}`, `"projectConfigRevision":2`, 200},
		{"preview", `{` + strings.Replace(data, `"expectedRevision":"`+migrationRevision+`",`, "", 1) + `}`, `"projectConfigRevision":2`, 200},
		{"apply", `{` + strings.Replace(data, `"expectedRevision":"`+migrationRevision+`",`, "", 1) + `,"previewHash":"` + hash + `"}`, "invalid_workflow_migration_record", 400},
		{"preview", `{` + strings.Replace(data, `"expectedRevision":"`+migrationRevision+`"`, `"expectedRevision":3`, 1) + `}`, "invalid_json", 400},
		{"apply", `{` + data + `,"previewHash":"` + hash + `"}`, `"revision":"` + migrationRevision + `"`, 200},
	} {
		request := httptest.NewRequest(http.MethodPost, route+row.operation, strings.NewReader(row.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != row.status || !strings.Contains(response.Body.String(), row.contains) {
			t.Fatalf("%s: got %d %q, want %d containing %q", row.operation, response.Code, response.Body, row.status, row.contains)
		}
	}
	if repo.calls != 3 || repo.actor.MemberID != "member" || repo.actor.TenantID != "tenant" || repo.project != "target" ||
		repo.input.ExpectedConfigRevision != 2 || len(repo.input.Records) != 1 || repo.hash != hash {
		t.Fatalf("unexpected migration command: %+v", repo)
	}
	record := repo.input.Records[0]
	if record.RecordID != "active" || record.ExpectedRevision != migrationRevision || record.TargetWorkflowID != "v2" ||
		len(record.NodeMappings) != 1 || record.NodeMappings[0].TargetNodeID != "review" ||
		len(record.RoleMappings) != 1 || record.RoleMappings[0].TargetRoleID != "reviewer" ||
		len(record.CompleteNodeIDs) != 1 || record.CompleteNodeIDs[0] != "prepare" {
		t.Fatalf("unexpected migration mappings: %+v", record)
	}
}
