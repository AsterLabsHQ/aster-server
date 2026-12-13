package server_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationHierarchyParentAddHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	one := 1
	const proposedRelation, concealedRelation = "hierarchy-proposed-parent", "hierarchy-concealed-parent"
	draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
	definition := draft.Configuration
	definition.Relations = append(definition.Relations,
		configmodel.Relation{ID: proposedRelation, Name: "公开父子关系", ReverseName: "公开父项",
			SourceTypeID: "ticket-world", TargetTypeID: "ticket-world", TargetMax: &one, Hierarchy: true},
		configmodel.Relation{ID: concealedRelation, Name: "内部父子关系", ReverseName: "内部父项",
			SourceTypeID: "ticket-world", TargetTypeID: "ticket-world", TargetMax: &one, Hierarchy: true},
	)
	draft = authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition})).require(t)
	authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})).require(t)

	parent := world.ticket("可见候选父项", "", "1", false)
	child := world.ticket("可见子项", "", "2", false)
	concealedParent := world.ticket("受限父项", "", "3", true)
	projectPath := "/open/v1/projects/" + world.project.ID
	linkPath := projectPath + "/links"
	childPath := projectPath + "/records/" + child.ID
	proposal := workitemmodel.Link{RelationID: proposedRelation, SourceID: parent.ID, TargetID: child.ID}
	concealed := workitemmodel.Link{RelationID: concealedRelation, SourceID: concealedParent.ID, TargetID: child.ID}

	world.http.request(http.MethodGet, projectPath+"/records/"+parent.ID, world.reader, nil, http.StatusOK)
	world.http.expectProblem(http.MethodGet, projectPath+"/records/"+concealedParent.ID, world.reader, nil,
		http.StatusNotFound, "record_not_found")
	query := world.query(http.MethodPost, world.reader, "", func(string) (string, any) { return linkPath, proposal })
	captureAdd := func() testworld.Response {
		t.Helper()
		pages, err := testworld.Capture(query)
		if err != nil || len(pages) != 1 {
			t.Fatalf("hierarchy add: expected one response, got %d: %v", len(pages), err)
		}
		return pages[0]
	}
	childDetail := world.get(world.reader, childPath)
	emptyChild := captureAuthzWorld(t, "child without a parent", childDetail, http.StatusOK, 1)
	before := captureAdd()
	switch before.Status {
	case http.StatusCreated:
		added := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, childPath, world.reader, nil, http.StatusOK)
		if added.Parent == nil || added.Parent.ID != parent.ID || added.Parent.RelationID != proposedRelation {
			t.Fatalf("successful creation did not attach the proposed parent: %+v", added.Parent)
		}
		// Restore the same child before adding the concealed edge.
		path := linkPath + "/" + proposal.RelationID + "/" + proposal.SourceID + "/" + proposal.TargetID
		world.http.request(http.MethodDelete, path, world.owner, nil, http.StatusNoContent)
	case http.StatusForbidden:
	default:
		t.Fatalf("unexpected parent add response: HTTP %d %s", before.Status, before.Body)
	}

	world.http.request(http.MethodPost, linkPath, world.owner, concealed, http.StatusCreated)
	occupiedChild := captureAuthzWorld(t, "child with a concealed parent", childDetail, http.StatusOK, 1)
	if err := testworld.Equal(emptyChild, occupiedChild); err != nil {
		t.Fatalf("fixture changed the editor's visible child: %v", err)
	}
	ownerChild := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, childPath, world.owner, nil, http.StatusOK)
	if ownerChild.Parent == nil || ownerChild.Parent.ID != concealedParent.ID || ownerChild.Parent.RelationID != concealedRelation {
		t.Fatalf("administrator must see the parent occupying the position: %+v", ownerChild.Parent)
	}
	world.http.expectProblem(http.MethodPost, linkPath, world.owner, proposal, http.StatusConflict, "record_hierarchy_parent_exists")

	after := captureAdd()
	if err := testworld.Equal([]testworld.Response{before}, []testworld.Response{after}); err != nil {
		t.Fatalf("concealed parent changed the hierarchy add response: empty HTTP %d %s, occupied HTTP %d %s (%v)",
			before.Status, before.Body, after.Status, after.Body, err)
	}
}
