package server_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestDetailFormAndRelatedViewRevisionsIgnoreHiddenEditsOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const formID, viewID, sourceID, relationID = "ticket-detail", "revision-links", "linked-tickets", "revision-related"
	const rankField = "rank-world"
	draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
	definition := draft.Configuration
	definition.Relations = append(definition.Relations, configmodel.Relation{
		ID: relationID, Name: "关联工作项", ReverseName: "被关联工作项", SourceTypeID: "ticket-world", TargetTypeID: "ticket-world",
	})
	formIndex := slices.IndexFunc(definition.Forms, func(form configmodel.ProjectForm) bool { return form.ID == formID })
	if formIndex < 0 {
		t.Fatalf("missing detail form %q", formID)
	}
	detail := &definition.Forms[formIndex]
	fieldIDs := make([]string, 0, len(detail.Fields))
	for _, field := range detail.Fields {
		fieldIDs = append(fieldIDs, field.FieldID)
	}
	detail.DetailLayout = &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{
		ID: "relationships", Name: "关联",
		Groups: []configmodel.ProjectDetailLayoutGroup{{ID: "details", Name: "详情字段", FieldIDs: fieldIDs}},
		RelatedViews: []configmodel.ProjectDetailRelatedView{{
			ID: viewID, Name: "关联工作项", Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
			Sources: []configmodel.ProjectDetailRelatedViewSource{{
				ID: sourceID, Name: "关联工作项", RelationID: relationID, Direction: "outbound",
				Filter: &viewsmodel.RecordQueryFilter{FieldID: rankField, Operator: "eq", AnchorFieldID: rankField},
			}},
		}},
	}}}
	draft = authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition})).require(t)
	authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})).require(t)

	anchor := world.ticket("Visible anchor", "Hidden anchor input", "1", false)
	first := world.ticket("First matching ticket", "Hidden row input", "1", false)
	second := world.ticket("Second matching ticket", "", "1", false)
	otherRank := world.ticket("Ticket at a different rank", "", "2", false)
	newLink := world.ticket("Attach after hidden edit", "", "1", false)
	staleLink := world.ticket("Do not attach under stale revision", "", "2", false)
	projectPath := "/open/v1/projects/" + world.project.ID
	for _, id := range []string{first.ID, second.ID, otherRank.ID} {
		world.http.request(http.MethodPost, projectPath+"/links", world.owner,
			workitemmodel.Link{RelationID: relationID, SourceID: anchor.ID, TargetID: id}, http.StatusCreated)
	}
	anchorPath := projectPath + "/records/" + anchor.ID
	formPath, relatedPath := anchorPath+"/detail-form", anchorPath+"/related-views/"+viewID
	formQuery := world.get(world.reader, formPath)
	pageQuery := world.query(http.MethodGet, world.reader, "nextCursor", func(cursor string) (string, any) {
		return relatedPath + "?limit=1&cursor=" + cursor, nil
	})
	beforeForm := captureAuthzWorld(t, "detail form before hidden PATCH", formQuery, http.StatusOK, 1)
	beforePages := captureAuthzWorld(t, "related view pages before hidden PATCH", pageQuery, http.StatusOK, 2)
	sourceLinksPath := anchorPath + "/links?viewId=" + viewID + "&sourceId=" + sourceID + "&limit=1"
	sourceLinksQuery := world.query(http.MethodGet, world.reader, "nextCursor", func(cursor string) (string, any) {
		return sourceLinksPath + "&cursor=" + url.QueryEscape(cursor), nil
	})
	sourceLinksBefore := captureAuthzWorld(t, "related source links before hidden PATCH", sourceLinksQuery, http.StatusOK, 2)
	var firstSourceLinks recordLinkHTTPPage
	if err := json.Unmarshal(sourceLinksBefore[0].Body, &firstSourceLinks); err != nil || firstSourceLinks.NextCursor == "" {
		t.Fatalf("related source did not return continuation: %v, %s", err, sourceLinksBefore[0].Body)
	}
	readerAnchor := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, anchorPath, world.reader, nil, http.StatusOK)
	var firstPage workitembiz.RecordRelatedViewPage
	if err := json.Unmarshal(beforePages[0].Body, &firstPage); err != nil || firstPage.NextCursor == "" ||
		!readerAnchor.Revision.Valid() || firstPage.AnchorRevision != readerAnchor.Revision {
		t.Fatalf("related view did not return the scoped anchor revision or continuation: %v, %+v", err, firstPage)
	}
	matching := map[string]bool{first.ID: true, second.ID: true}
	for _, page := range beforePages {
		var related workitembiz.RecordRelatedViewPage
		if err := json.Unmarshal(page.Body, &related); err != nil || len(related.Items) != 1 {
			t.Fatalf("invalid related view page: %v, %s", err, page.Body)
		}
		row := related.Items[0]
		if !matching[row.RecordID] {
			t.Fatalf("anchor rank filter returned a nonmatching or repeated ticket: %s", row.RecordID)
		}
		delete(matching, row.RecordID)
		item := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, projectPath+"/records/"+row.RecordID,
			world.reader, nil, http.StatusOK)
		if !row.Revision.Valid() || row.Revision != item.Revision {
			t.Fatalf("related item used a different revision than its visible detail: %+v", row)
		}
	}
	var form workitemmodel.RecordForm
	if err := json.Unmarshal(beforeForm[0].Body, &form); err != nil || form.RecordRevision != readerAnchor.Revision {
		t.Fatalf("form did not return the scoped work item revision: %v, %s", err, beforeForm[0].Body)
	}
	if _, readable := readerAnchor.Values["notes-world"]; readable {
		t.Fatal("reader can see the hidden test field")
	}
	for _, id := range []string{anchor.ID, first.ID} {
		itemPath := projectPath + "/records/" + id
		owner := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, itemPath, world.owner, nil, http.StatusOK)
		changed := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodPatch, itemPath, world.owner,
			map[string]any{"revision": owner.Revision, "values": map[string]string{"notes-world": "New hidden text"}}, http.StatusOK)
		if changed.Revision == owner.Revision {
			t.Fatal("owner's hidden-field edit did not advance the owner's revision")
		}
	}
	if err := testworld.Equal(beforeForm, captureAuthzWorld(t, "detail form after hidden PATCH", formQuery, http.StatusOK, 1)); err != nil {
		t.Fatal(err)
	}
	if err := testworld.Equal(beforePages, captureAuthzWorld(t, "related view pages after hidden PATCH", pageQuery, http.StatusOK, 2)); err != nil {
		t.Fatal(err)
	}
	continueQuery := pageQuery
	continueQuery.InitialCursor = firstPage.NextCursor
	if err := testworld.Equal(beforePages[1:], captureAuthzWorld(t, "old related view cursor after hidden PATCH", continueQuery, http.StatusOK, 1)); err != nil {
		t.Fatal(err)
	}
	sourceContinueQuery := sourceLinksQuery
	sourceContinueQuery.InitialCursor = firstSourceLinks.NextCursor
	if err := testworld.Equal(sourceLinksBefore[1:], captureAuthzWorld(t, "old related source cursor after hidden PATCH", sourceContinueQuery, http.StatusOK, 1)); err != nil {
		t.Fatal(err)
	}
	linkInput := workitembiz.CreateRecordLinkFromViewInput{
		ViewID: viewID, SourceID: sourceID, RecordID: newLink.ID, ExpectedFormID: firstPage.FormID,
		ExpectedConfigRevision: firstPage.ConfigRevision, ExpectedAnchorRevision: firstPage.AnchorRevision,
	}
	world.http.request(http.MethodPost, anchorPath+"/links", world.reader, linkInput, http.StatusCreated)

	edited := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodPatch, anchorPath, world.reader,
		map[string]any{"revision": readerAnchor.Revision, "values": map[string]int{rankField: 2}}, http.StatusOK)
	afterForm := configurationHTTPDecode[workitemmodel.RecordForm](world.http, http.MethodGet, formPath, world.reader, nil, http.StatusOK)
	afterPage := configurationHTTPDecode[workitembiz.RecordRelatedViewPage](world.http, http.MethodGet, relatedPath+"?limit=1", world.reader, nil, http.StatusOK)
	if edited.Revision == readerAnchor.Revision || afterForm.RecordRevision != edited.Revision || afterPage.AnchorRevision != edited.Revision {
		t.Fatal("visible anchor operand update did not advance the form and related view revisions")
	}
	if len(afterPage.Items) != 1 || afterPage.Items[0].RecordID != otherRank.ID || afterPage.NextCursor != "" {
		t.Fatalf("related view did not use the new anchor rank: %+v", afterPage)
	}
	captureAuthzWorld(t, "old related view cursor after a visible PATCH", continueQuery, http.StatusConflict, 1)
	captureAuthzWorld(t, "old related source cursor after a visible PATCH", sourceContinueQuery, http.StatusConflict, 1)
	linkInput.RecordID = staleLink.ID
	world.http.expectProblem(http.MethodPost, anchorPath+"/links", world.reader, linkInput, http.StatusConflict, "stale_record_link_view")
}
