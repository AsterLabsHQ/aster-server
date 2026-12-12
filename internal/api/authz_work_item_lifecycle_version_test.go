package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"ones.local/backend/internal/contracts/workitemcontract"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/tools/testworld"
)

func TestWorkItemLifecycleRevisionHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	item := world.ticket("Lifecycle revision target", "private before archive", "1", false)
	project := "/open/v1/projects/" + world.project.ID
	path := project + "/records/" + item.ID
	get := func(actor string) domainworkitem.WorkItemSnapshot {
		t.Helper()
		return decodeAdjacentWorkItem(t, world.http.request(http.MethodGet, path, actor, nil, http.StatusOK))
	}
	command := func(actor, action string, revision workitemcontract.WorkItemRevision, status int) []byte {
		t.Helper()
		return world.http.request(http.MethodPost, path+":"+action, actor, map[string]workitemcontract.WorkItemRevision{"revision": revision}, status)
	}
	archivedRevision := func(actor string) workitemcontract.WorkItemRevision {
		t.Helper()
		var page struct {
			Items []domainworkitem.WorkItemSnapshot
		}
		body := world.http.request(http.MethodGet, project+"/records/archived", actor, nil, http.StatusOK)
		if err := json.Unmarshal(body, &page); err != nil || len(page.Items) != 1 || page.Items[0].ID != item.ID || !page.Items[0].Revision.Valid() {
			t.Fatalf("archive page omitted the work item or scoped revision: %v %s", err, body)
		}
		return page.Items[0].Revision
	}
	initial := get(world.reader)
	observe := func(action string) testworld.Query {
		return world.query(http.MethodPost, world.reader, "", func(string) (string, any) {
			return path + ":" + action, map[string]workitemcontract.WorkItemRevision{"revision": initial.Revision}
		})
	}
	restricted := observe("archive")
	noOpRestore := observe("restore")
	before := captureAuthzWorld(t, "archive denied before hidden edit", restricted, http.StatusForbidden, 1)
	beforeRestore := captureAuthzWorld(t, "active item restore before hidden edit", noOpRestore, http.StatusOK, 1)
	if !strings.Contains(string(before[0].Body), `"code":"record_lifecycle_topology_authority_required"`) {
		t.Fatalf("restricted archive returned %s", before[0].Body)
	}
	owner := get(world.owner)
	hidden := decodeAdjacentWorkItem(t, world.http.request(http.MethodPatch, path, world.owner,
		map[string]any{"revision": owner.Revision, "values": map[string]string{"notes-world": "private after archive"}}, http.StatusOK))
	if hidden.Revision == owner.Revision || get(world.reader).Revision != initial.Revision {
		t.Fatal("hidden test mutation must advance only the authorized projection")
	}
	after := captureAuthzWorld(t, "archive denied after hidden edit", restricted, http.StatusForbidden, 1)
	if err := testworld.Equal(before, after); err != nil {
		t.Fatal(err)
	}
	afterRestore := captureAuthzWorld(t, "active item restore after hidden edit", noOpRestore, http.StatusOK, 1)
	if err := testworld.Equal(beforeRestore, afterRestore); err != nil {
		t.Fatal(err)
	}
	archived := decodeAdjacentWorkItem(t, command(world.owner, "archive", hidden.Revision, http.StatusOK))
	if archived.ArchivedAt == nil || archived.Revision == hidden.Revision || archivedRevision(world.owner) != archived.Revision {
		t.Fatal("archive did not advance the lifecycle revision shared with the archive page")
	}
	readerArchiveRevision := archivedRevision(world.reader)
	if readerArchiveRevision == initial.Revision || readerArchiveRevision == archived.Revision {
		t.Fatal("archive page reused another lifecycle or caller's revision")
	}
	restored := decodeAdjacentWorkItem(t, command(world.reader, "restore", readerArchiveRevision, http.StatusOK))
	if restored.ArchivedAt != nil || restored.Revision == initial.Revision || restored.Revision == readerArchiveRevision {
		t.Fatal("archive/restore ABA reused a prior work item revision")
	}
	if body := command(world.reader, "restore", readerArchiveRevision, http.StatusConflict); !strings.Contains(string(body), `"code":"stale_revision"`) {
		t.Fatalf("stale lifecycle command returned %s", body)
	}
	if after := get(world.owner); string(after.Values["notes-world"]) != `"private after archive"` {
		t.Fatalf("a lifecycle command changed private persisted data: %+v", after.Values)
	}
}

func TestWorkItemRecycleRevisionHTTPABAOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	item := world.ticket("Recycle revision target", "", "1", false)
	project := "/open/v1/projects/" + world.project.ID
	path := project + "/records/" + item.ID
	recycle := project + "/record-recycle-bin"
	restore := recycle + "/" + item.ID + ":restore"
	get := func() domainworkitem.WorkItemSnapshot {
		t.Helper()
		return decodeAdjacentWorkItem(t, world.http.request(http.MethodGet, path, world.owner, nil, http.StatusOK))
	}
	remove := func(revision workitemcontract.WorkItemRevision) workitemcontract.WorkItemRevision {
		t.Helper()
		world.http.request(http.MethodDelete, path+"?revision="+string(revision), world.owner, nil, http.StatusNoContent)
		var page domainworkitem.RecordRecycleBinPage
		body := world.http.request(http.MethodGet, recycle, world.owner, nil, http.StatusOK)
		if err := json.Unmarshal(body, &page); err != nil || len(page.Items) != 1 || page.Items[0].ID != item.ID ||
			!page.Items[0].Revision.Valid() || page.Items[0].Revision == revision {
			t.Fatalf("expected an independent tombstone revision: %v %s", err, body)
		}
		return page.Items[0].Revision
	}
	recoverItem := func(revision workitemcontract.WorkItemRevision, status int) workitemcontract.WorkItemRevision {
		t.Helper()
		body := world.http.request(http.MethodPost, restore, world.owner, map[string]workitemcontract.WorkItemRevision{"revision": revision}, status)
		if status != http.StatusOK {
			if !strings.Contains(string(body), `"code":"stale_revision"`) {
				t.Fatalf("unexpected recover error: %s", body)
			}
			return ""
		}
		var entry domainworkitem.RecordRecycleBinEntry
		if err := json.Unmarshal(body, &entry); err != nil || entry.ID != item.ID || !entry.Revision.Valid() ||
			entry.Revision != get().Revision {
			t.Fatalf("restore did not return the current live revision: %v %s", err, body)
		}
		return entry.Revision
	}
	active := get().Revision
	first := remove(active)
	recoverItem(active, http.StatusConflict)
	restored := recoverItem(first, http.StatusOK)
	second := remove(restored)
	if second == first {
		t.Fatal("a later deletion reused a tombstone revision")
	}
	recoverItem(first, http.StatusConflict)
	recoverItem(second, http.StatusOK)
}
