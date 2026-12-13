package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationBoundedRelationCommandsHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const singleSource, bothBounded = "single-local-source", "bounded-local-pair"
	const viewID, sourceID, formID = "local-capacity-view", "local-peers", "ticket-detail"
	one := 1
	draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
	definition := draft.Configuration
	definition.Relations = append(definition.Relations,
		configmodel.Relation{ID: singleSource, Name: "单目标", ReverseName: "来源", SourceTypeID: "ticket-world", TargetTypeID: "ticket-world", SourceMax: &one},
		configmodel.Relation{ID: bothBounded, Name: "配对目标", ReverseName: "配对来源", SourceTypeID: "ticket-world", TargetTypeID: "ticket-world",
			SourceMax: &one, TargetMax: &one},
	)
	form := slices.IndexFunc(definition.Forms, func(form configmodel.ProjectForm) bool { return form.ID == formID })
	if form < 0 {
		t.Fatalf("missing fixture detail form %s", formID)
	}
	detailForm := &definition.Forms[form]
	fieldIDs := make([]string, 0, len(detailForm.Fields))
	for _, field := range detailForm.Fields {
		fieldIDs = append(fieldIDs, field.FieldID)
	}
	detailForm.DetailLayout = &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{
		ID: "relationships", Name: "关联",
		Groups: []configmodel.ProjectDetailLayoutGroup{{ID: "details", Name: "详情字段", FieldIDs: fieldIDs}},
		RelatedViews: []configmodel.ProjectDetailRelatedView{{
			ID: viewID, Name: "限定关联", Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
			Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "工作项", RelationID: singleSource, Direction: "outbound"}},
		}},
	}}}
	draft = authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition})).require(t)
	published := authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})).require(t)

	projectPath := "/open/v1/projects/" + world.project.ID
	linkPath := projectPath + "/links"
	makeRequest := func(world authzWorkItemWorld, path, auth string, body any) testworld.Query {
		return world.query(http.MethodPost, auth, "", func(string) (string, any) { return path, body })
	}
	captureMutation := func(t *testing.T, query testworld.Query) []testworld.Response {
		t.Helper()
		pages, err := testworld.Capture(query)
		if err != nil || len(pages) != 1 {
			t.Fatalf("expected one HTTP response, got %d: %v", len(pages), err)
		}
		return pages
	}
	assertParity := func(t *testing.T, label string, before, after []testworld.Response) {
		t.Helper()
		if err := testworld.Equal(before, after); err != nil {
			t.Errorf("%s depended on a hidden relation edge: HTTP %d %s versus HTTP %d %s (%v)",
				label, before[0].Status, before[0].Body, after[0].Status, after[0].Body, err)
		}
	}
	recordLinks := func(recordID, relationID, direction string) string {
		return projectPath + "/records/" + recordID + "/links?relationId=" + relationID + "&direction=" + direction
	}

	t.Run("preview and attach to the bounded anchor", func(t *testing.T) {
		world := world
		world.http.t = t
		anchor := world.ticket("Readable attach anchor", "", "1", false)
		peer := world.ticket("Readable candidate", "", "2", false)
		hidden := world.ticket("Unreadable attached peer", "", "3", true)
		world.http.expectProblem(http.MethodGet, projectPath+"/records/"+hidden.ID, world.reader, nil, http.StatusNotFound, "record_not_found")
		path := projectPath + "/records/" + anchor.ID + "/related-views/" + viewID + "/sources/" + sourceID
		anchorPath := projectPath + "/records/" + anchor.ID
		ownerAnchor := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, anchorPath, world.owner, nil, http.StatusOK)
		body := map[string]any{
			"items": []crossspacemodel.RelatedViewAttachTarget{{ProjectID: world.project.ID, RecordID: peer.ID}},
			"localGuard": map[string]any{
				"expectedConfigRevision": published.Revision, "expectedFormId": formID, "expectedAnchorRevision": ownerAnchor.Revision,
			},
		}
		ownerPreview := configurationHTTPDecode[crossspacemodel.RelatedViewAttachPreview](world.http, http.MethodPost, path+":preview-attach", world.owner, body, http.StatusOK)
		if ownerPreview.PreviewHash == "" || len(ownerPreview.Items) != 1 {
			t.Fatalf("preview fixture did not reach guarded planning: %+v", ownerPreview)
		}
		readerAnchor := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, anchorPath, world.reader, nil, http.StatusOK)
		body["localGuard"].(map[string]any)["expectedAnchorRevision"] = readerAnchor.Revision
		preview := makeRequest(world, path+":preview-attach", world.reader, body)
		attach := makeRequest(world, path+":attach", world.reader, body)
		beforePreview := captureMutation(t, preview)
		if beforePreview[0].Status != http.StatusOK && beforePreview[0].Status != http.StatusForbidden {
			t.Fatalf("unexpected empty-position preview: HTTP %d %s", beforePreview[0].Status, beforePreview[0].Body)
		}
		beforeAttach := captureMutation(t, attach)
		switch beforeAttach[0].Status {
		case http.StatusOK:
			// Use the normal command to restore the empty position before the
			// protected change. Record, form and configuration revisions stay fixed.
			world.http.request(http.MethodDelete, linkPath+"/"+singleSource+"/"+anchor.ID+"/"+peer.ID, world.owner, nil, http.StatusNoContent)
		case http.StatusForbidden:
		default:
			t.Fatalf("unexpected empty-position attach: HTTP %d %s", beforeAttach[0].Status, beforeAttach[0].Body)
		}
		listPath := recordLinks(anchor.ID, singleSource, "outbound")
		visibleBefore := captureAuthzWorld(t, "editor links before protected attach", world.get(world.reader, listPath), http.StatusOK, 1)
		protected := workitemmodel.Link{RelationID: singleSource, SourceID: anchor.ID, TargetID: hidden.ID}
		world.http.request(http.MethodPost, linkPath, world.owner, protected, http.StatusCreated)
		visibleAfter := captureAuthzWorld(t, "editor links after protected attach", world.get(world.reader, listPath), http.StatusOK, 1)
		assertParity(t, "readable association list", visibleBefore, visibleAfter)
		ownerLinks := configurationHTTPDecode[recordLinkHTTPPage](world.http, http.MethodGet, listPath, world.owner, nil, http.StatusOK)
		if len(ownerLinks.Items) != 1 || ownerLinks.Items[0].Link != protected {
			t.Fatalf("owner did not see the occupied association: %+v", ownerLinks.Items)
		}
		body["localGuard"].(map[string]any)["expectedAnchorRevision"] = ownerAnchor.Revision
		world.http.expectProblem(http.MethodPost, path+":preview-attach", world.owner, body, http.StatusConflict, "relation_limit")
		body["localGuard"].(map[string]any)["expectedAnchorRevision"] = readerAnchor.Revision
		assertParity(t, "preview", beforePreview, captureMutation(t, preview))
		assertParity(t, "attach", beforeAttach, captureMutation(t, attach))
	})

	t.Run("replace with a bounded existing peer", func(t *testing.T) {
		world := world
		world.http.t = t
		anchor := world.ticket("Readable replacement anchor", "", "1", false)
		previous := world.ticket("Readable current peer", "", "2", false)
		next := world.ticket("Readable replacement peer", "", "3", false)
		hidden := world.ticket("Unreadable occupant of target slot", "", "4", true)
		world.http.expectProblem(http.MethodGet, projectPath+"/records/"+hidden.ID, world.reader, nil, http.StatusNotFound, "record_not_found")
		old := workitemmodel.Link{RelationID: bothBounded, SourceID: anchor.ID, TargetID: previous.ID}
		world.http.request(http.MethodPost, linkPath, world.owner, old, http.StatusCreated)
		replacePath := linkPath + "/" + bothBounded + ":replace"
		replace := workitembiz.ReplaceLinkInput{Direction: "outbound", AnchorID: anchor.ID, PreviousID: previous.ID,
			ReplacementID: next.ID, ExpectedConfigRevision: published.Revision}
		query := makeRequest(world, replacePath, world.reader, replace)
		before := captureMutation(t, query)
		switch before[0].Status {
		case http.StatusOK:
			undo := replace
			undo.PreviousID, undo.ReplacementID = undo.ReplacementID, undo.PreviousID
			world.http.request(http.MethodPost, replacePath, world.owner, undo, http.StatusOK)
		case http.StatusForbidden:
		default:
			t.Fatalf("unexpected empty-target replacement: HTTP %d %s", before[0].Status, before[0].Body)
		}
		listPath := recordLinks(next.ID, bothBounded, "inbound")
		visibleBefore := captureAuthzWorld(t, "editor inbound links before protected link", world.get(world.reader, listPath), http.StatusOK, 1)
		protected := workitemmodel.Link{RelationID: bothBounded, SourceID: hidden.ID, TargetID: next.ID}
		world.http.request(http.MethodPost, linkPath, world.owner, protected, http.StatusCreated)
		visibleAfter := captureAuthzWorld(t, "editor inbound links after protected link", world.get(world.reader, listPath), http.StatusOK, 1)
		assertParity(t, "replacement target link list", visibleBefore, visibleAfter)
		world.http.expectProblem(http.MethodPost, replacePath, world.owner, replace, http.StatusConflict, "relation_limit")
		assertParity(t, "replacement", before, captureMutation(t, query))
		anchorLinks := configurationHTTPDecode[recordLinkHTTPPage](world.http, http.MethodGet,
			recordLinks(anchor.ID, bothBounded, "outbound"), world.reader, nil, http.StatusOK)
		if len(anchorLinks.Items) != 1 || anchorLinks.Items[0].Link != old {
			t.Fatalf("rejected replacement changed the visible old edge: %+v", anchorLinks.Items)
		}
	})

	t.Run("fresh bounded position and witnessed single-slot replacement", func(t *testing.T) {
		world := world
		world.http.t = t
		peer := world.ticket("Readable uncapped initial-link peer", "", "1", false)
		input := workitemmodel.CreateWorkItemInput{TypeID: "ticket-world", Title: "Fresh bounded position",
			Values:       map[string]json.RawMessage{"state-world": json.RawMessage(`"done-world"`)},
			InitialLinks: []workitemmodel.CreateRecordInitialLink{{RelationID: singleSource, Direction: "forward", RecordID: peer.ID}},
		}
		fresh := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodPost, projectPath+"/records", world.reader, input, http.StatusCreated)
		listPath := recordLinks(fresh.ID, singleSource, "outbound")
		initialLinks := configurationHTTPDecode[recordLinkHTTPPage](world.http, http.MethodGet, listPath, world.reader, nil, http.StatusOK)
		if len(initialLinks.Items) != 1 || initialLinks.Items[0].TargetID != peer.ID {
			t.Fatalf("new record did not keep its initial relation in its fresh bounded position: %+v", initialLinks.Items)
		}
		next := world.ticket("Readable uncapped replacement peer", "", "2", false)
		replace := workitembiz.ReplaceLinkInput{Direction: "outbound", AnchorID: fresh.ID, PreviousID: peer.ID,
			ReplacementID: next.ID, ExpectedConfigRevision: published.Revision}
		link := configurationHTTPDecode[workitemmodel.Link](world.http, http.MethodPost, linkPath+"/"+singleSource+":replace", world.reader, replace, http.StatusOK)
		if link != (workitemmodel.Link{RelationID: singleSource, SourceID: fresh.ID, TargetID: next.ID}) {
			t.Fatalf("known single-slot replacement lost the uncapped new edge: %+v", link)
		}
	})
}
