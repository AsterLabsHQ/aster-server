package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestWorkItemBatchRevisionHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	workItem := world.ticket("Batch revision target", "private before", "1", false)
	project := "/open/v1/projects/" + world.project.ID
	path := project + "/records/" + workItem.ID
	batchPath := project + "/records/batch-update:"
	get := func(actor string) workitembiz.WorkItemSnapshot {
		t.Helper()
		return decodeAdjacentWorkItem(t, world.http.request(http.MethodGet, path, actor, nil, http.StatusOK))
	}
	change := func(actor string, item workitembiz.WorkItemSnapshot, field string, value any) workitembiz.WorkItemSnapshot {
		t.Helper()
		return decodeAdjacentWorkItem(t, world.http.request(http.MethodPatch, path, actor, map[string]any{
			"revision": item.Revision, "values": map[string]any{field: value},
		}, http.StatusOK))
	}
	config := authzWorldResult(world.definitions.Config(world.ctx, world.adminActor, world.project.ID)).require(t)
	initial := get(world.reader)
	request := workitembiz.RecordBatchUpdateInput{ExpectedConfigRevision: config.Revision,
		Items:  []workitembiz.RecordBatchUpdateItem{{ID: workItem.ID, Revision: initial.Revision}},
		Values: map[string]workitembiz.RecordBatchFieldChange{"rank-world": {Set: json.RawMessage("2")}},
	}
	preview := world.query(http.MethodPost, world.reader, "", func(string) (string, any) {
		return batchPath + "preview", request
	})
	before := captureAuthzWorld(t, "batch preflight before hidden mutation", preview, http.StatusOK, 1)
	owner := get(world.owner)
	hidden := change(world.owner, owner, "notes-world", "private after")
	if hidden.Revision == owner.Revision {
		t.Fatal("fixture did not commit a privileged edit")
	}
	after := captureAuthzWorld(t, "batch preflight after hidden mutation", preview, http.StatusOK, 1)
	if err := testworld.Equal(before, after); err != nil {
		t.Fatal(err)
	}
	var plan workitembiz.RecordBatchUpdatePreview
	if err := json.Unmarshal(before[0].Body, &plan); err != nil || !plan.CanApply || plan.PreviewHash == "" {
		t.Fatalf("valid preview missing: %v %s", err, before[0].Body)
	}
	request.PreviewHash = plan.PreviewHash
	var applied workitembiz.WorkItemBatchResult
	body := world.http.request(http.MethodPost, batchPath+"apply", world.reader, request, http.StatusOK)
	if err := json.Unmarshal(body, &applied); err != nil || len(applied.Items) != 1 || !applied.Items[0].Revision.Valid() ||
		applied.Items[0].Revision == initial.Revision {
		t.Fatalf("expected a scoped receipt after the visible change: %v %s", err, body)
	}
	if updated := get(world.owner); string(updated.Values["notes-world"]) != `"private after"` {
		t.Fatalf("batch changed private persisted data: %+v", updated.Values)
	}

	request.PreviewHash = ""
	request.Items = []workitembiz.RecordBatchUpdateItem{{ID: applied.Items[0].ID, Revision: applied.Items[0].Revision}}
	body = world.http.request(http.MethodPost, batchPath+"preview", world.reader, request, http.StatusOK)
	if err := json.Unmarshal(body, &plan); err != nil || !plan.CanApply || plan.PreviewHash == "" {
		t.Fatalf("expected a no-op preflight: %v %s", err, body)
	}
	current := get(world.reader)
	moved := change(world.reader, current, "rank-world", 3)
	reverted := change(world.reader, moved, "rank-world", 2)
	if reverted.Revision == current.Revision {
		t.Fatal("visible ABA reused the preflight work item revision")
	}
	request.PreviewHash = plan.PreviewHash
	body = world.http.request(http.MethodPost, batchPath+"apply", world.reader, request, http.StatusConflict)
	if !strings.Contains(string(body), `"code":"stale_revision"`) {
		t.Fatalf("batch confirmed an earlier visible generation: %s", body)
	}
}

func decodeAdjacentWorkItem(t *testing.T, body []byte) workitembiz.WorkItemSnapshot {
	t.Helper()
	var item workitembiz.WorkItemSnapshot
	if err := json.Unmarshal(body, &item); err != nil || !item.Revision.Valid() {
		t.Fatalf("invalid work item revision: %v %s", err, body)
	}
	return item
}
