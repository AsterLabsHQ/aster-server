package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationHierarchyInitialLinkHTTPOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const rootType, leafType = "hierarchy-root", "hierarchy-leaf"
	const bounded, recursive = "hierarchy-bounded", "hierarchy-recursive"
	draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
	definition := draft.Configuration
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{ID: rootType, Key: rootType, Name: "层级根类型"},
		configmodel.ProjectWorkItemType{ID: leafType, Key: leafType, Name: "层级叶类型"},
	)
	definition.Relations = append(definition.Relations,
		configmodel.Relation{ID: bounded, Name: "层级叶子", ReverseName: "有限父项", SourceTypeID: rootType, TargetTypeID: leafType, Hierarchy: true},
		configmodel.Relation{ID: recursive, Name: "递归子项", ReverseName: "递归父项", SourceTypeID: "ticket-world", TargetTypeID: "ticket-world", Hierarchy: true},
	)
	draft = authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition})).require(t)
	authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})).require(t)

	projectPath := "/open/v1/projects/" + world.project.ID
	recordsPath, linksPath := projectPath+"/records", projectPath+"/links"
	makeRoot := func(title string) workitemmodel.Record {
		t.Helper()
		return authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID,
			workitemmodel.CreateWorkItemInput{TypeID: rootType, Title: title}, "")).require(t)
	}
	parent, other := makeRoot("可见父项"), makeRoot("另一可见父项")
	input := workitemmodel.CreateWorkItemInput{TypeID: leafType, Title: "管理员新建层级项",
		InitialLinks: []workitemmodel.CreateRecordInitialLink{{RelationID: bounded, Direction: "reverse", RecordID: parent.ID}}}
	child := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodPost, recordsPath, world.owner, input, http.StatusCreated)
	assertParent := func(id string) {
		t.Helper()
		record := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, recordsPath+"/"+child.ID, world.reader, nil, http.StatusOK)
		if record.Parent == nil || record.Parent.ID != id || record.Parent.RelationID != bounded {
			t.Fatalf("child has unexpected hierarchy parent: %+v", record.Parent)
		}
	}
	assertParent(parent.ID)
	world.http.request(http.MethodPost, linksPath, world.reader,
		workitemmodel.Link{RelationID: bounded, SourceID: parent.ID, TargetID: child.ID}, http.StatusCreated)
	schema := configurationHTTPDecode[workitembiz.ProjectRecordSchema](world.http, http.MethodGet, projectPath+"/record-schema", world.reader, nil, http.StatusOK)
	move := workitembiz.ReplaceLinkInput{Direction: "inbound", AnchorID: child.ID, PreviousID: parent.ID,
		ReplacementID: other.ID, ExpectedConfigRevision: schema.ConfigRevision}
	world.http.expectProblem(http.MethodPost, linksPath+"/"+bounded+":replace", world.reader, move,
		http.StatusForbidden, "record_hierarchy_write_forbidden")
	assertParent(parent.ID)
	world.http.request(http.MethodPost, linksPath+"/"+bounded+":replace", world.owner, move, http.StatusOK)
	assertParent(other.ID)

	candidate := world.ticket("看不到祖先的递归父项", "", "1", false)
	recursiveInput := workitemmodel.CreateWorkItemInput{TypeID: "ticket-world", Title: "递归子项",
		Values:       map[string]json.RawMessage{"state-world": json.RawMessage(`"done-world"`)},
		InitialLinks: []workitemmodel.CreateRecordInitialLink{{RelationID: recursive, Direction: "reverse", RecordID: candidate.ID}}}
	command := world.query(http.MethodPost, world.reader, "", func(string) (string, any) { return recordsPath, recursiveInput })
	before := captureAuthzWorld(t, "recursive parent without a retained ancestry", command, http.StatusForbidden, 1)
	candidateDetail := world.get(world.reader, recordsPath+"/"+candidate.ID)
	visibleBefore := captureAuthzWorld(t, "visible recursive parent without hidden ancestors", candidateDetail, http.StatusOK, 1)
	current := candidate
	for i := 1; i <= 10; i++ {
		hidden := world.ticket(fmt.Sprintf("受限祖先 %d", i), "", "2", true)
		world.http.request(http.MethodPost, linksPath, world.owner,
			workitemmodel.Link{RelationID: recursive, SourceID: hidden.ID, TargetID: current.ID}, http.StatusCreated)
		current = hidden
	}
	world.http.expectProblem(http.MethodGet, recordsPath+"/"+current.ID, world.reader, nil, http.StatusNotFound, "record_not_found")
	visibleAfter := captureAuthzWorld(t, "visible recursive parent with a hidden ancestor chain", candidateDetail, http.StatusOK, 1)
	if err := testworld.Equal(visibleBefore, visibleAfter); err != nil {
		t.Fatalf("ancestor fixture changed the editor's projected candidate: %v", err)
	}
	world.http.expectProblem(http.MethodPost, recordsPath, world.owner, recursiveInput, http.StatusConflict, "record_hierarchy_too_deep")
	after := captureAuthzWorld(t, "recursive parent with ten concealed retained ancestors", command, http.StatusForbidden, 1)
	if err := testworld.Equal(before, after); err != nil {
		t.Fatalf("hidden ancestors changed the quick-create response: %v", err)
	}
}
