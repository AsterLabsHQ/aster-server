package server_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationRecordHistoryRestrictedRelationSelectorOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	const selector = "history-selector"
	const publicRelation, restrictedRelation = "history-public", "history-restricted"
	draft := world.http.definitionDraft(world.owner, world.project.ID)
	definition := draft.read().Configuration
	definition.Fields = append(definition.Fields, configmodel.ProjectField{
		ID: selector, Key: selector, Name: "受限关联分类", Kind: "select",
		Options: []crossspacemodel.CandidateFieldOption{{ID: "eligible", Label: "可关联"}},
	})
	kind := &definition.Types[0]
	kind.FieldBindings = append(kind.FieldBindings, configmodel.ProjectFieldBinding{FieldID: selector})
	for i := range definition.Forms {
		if definition.Forms[i].ID == kind.CreateFormID {
			definition.Forms[i].Fields = append(definition.Forms[i].Fields, configmodel.ProjectFormField{FieldID: selector})
		}
	}
	definition.Relations = append(definition.Relations,
		configmodel.Relation{ID: publicRelation, Name: "可见关联", ReverseName: "可见反向关联", SourceTypeID: kind.ID, TargetTypeID: kind.ID},
		configmodel.Relation{ID: restrictedRelation, Name: "受限关联", ReverseName: "受限反向关联", SourceTypeID: kind.ID, TargetTypeID: kind.ID,
			TargetFieldID: selector, TargetOptionID: "eligible"},
	)
	draft.publish(draft.save(definition))

	source := world.ticket("可见来源", "来源记录说明", "1", false)
	target := authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: kind.ID, Title: "可见目标", Values: map[string]json.RawMessage{
			"state-world": json.RawMessage(`"done-world"`), selector: json.RawMessage(`"eligible"`),
		},
	}, "")).require(t)
	// Published definitions require a public selector. Exercise the runtime fail-closed
	// rule with restricted metadata seeded only in this test database.
	result := authzWorldResult(world.db.ExecContext(world.ctx, `UPDATE field_defs SET read_role_ids=ARRAY[$5::text]
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,$3,$4)`,
		world.admin.TenantID, world.project.ID, kind.ID, selector, "review-lead")).require(t)
	if changed := authzWorldResult(result.RowsAffected()).require(t); changed != 1 {
		t.Fatalf("updated %d relation selectors, want 1", changed)
	}
	visible := workitemmodel.Link{RelationID: publicRelation, SourceID: source.ID, TargetID: target.ID}
	hidden := workitemmodel.Link{RelationID: restrictedRelation, SourceID: source.ID, TargetID: target.ID}
	authzWorldResult(world.workItems.CreateLink(world.ctx, workItemActorForAPITest(t, world.admin), world.project.ID, visible)).require(t)

	project := "/open/v1/projects/" + world.project.ID
	path := func(recordID string) string { return project + "/records/" + recordID }
	linkList := func(recordID, credential string) recordLinkHTTPPage {
		t.Helper()
		return authzImportDecode[recordLinkHTTPPage](t, world.get(credential, path(recordID)+"/links"), http.StatusOK)
	}
	history := func(recordID string) testworld.Query {
		return world.query(http.MethodGet, world.reader, "nextCursor", func(cursor string) (string, any) {
			search := url.Values{"limit": {"1"}}
			if cursor != "" {
				search.Set("cursor", cursor)
			}
			return path(recordID) + "/history?" + search.Encode(), nil
		})
	}

	before := make(map[string][]testworld.Response)
	for _, id := range []string{source.ID, target.ID} {
		item := authzImportDecode[workitembiz.WorkItemSnapshot](t, world.get(world.reader, path(id)), http.StatusOK)
		if item.ID != id || item.Values[selector] != nil {
			t.Fatalf("record or selector fixture is incorrect: %+v", item)
		}
		before[id] = captureAuthzWorld(t, "history before adding a restricted edge", history(id), http.StatusOK, 2)
	}

	assertSameHistory := func(phase string) {
		t.Helper()
		for _, id := range []string{source.ID, target.ID} {
			links := linkList(id, world.reader)
			if len(links.Items) != 1 || links.Items[0].RelationID != publicRelation {
				t.Fatalf("%s: ordinary link list %s did not match the visible edge: %+v", phase, id, links)
			}
			pages := captureAuthzWorld(t, phase, history(id), http.StatusOK, 2)
			if err := testworld.Equal(before[id], pages); err != nil {
				t.Fatalf("%s, work item %s: %v", phase, id, err)
			}
		}
	}

	authzWorldResult(world.workItems.CreateLink(world.ctx, workItemActorForAPITest(t, world.admin), world.project.ID, hidden)).require(t)
	if links := linkList(source.ID, world.owner); len(links.Items) != 2 ||
		!slices.ContainsFunc(links.Items, func(item recordLinkHTTPItem) bool { return item.RelationID == restrictedRelation }) {
		t.Fatalf("administrator could not see the added private edge: %+v", links)
	}
	assertSameHistory("history after adding a restricted edge")

	if err := world.workItems.DeleteLink(world.ctx, workItemActorForAPITest(t, world.admin), world.project.ID, hidden); err != nil {
		t.Fatal(err)
	}
	adminHistory := authzImportDecode[workitembiz.RecordHistoryPage](t, world.get(world.owner, path(source.ID)+"/history"), http.StatusOK)
	for _, kind := range []string{"work_item.linked", "work_item.unlinked"} {
		if !slices.ContainsFunc(adminHistory.Items, func(item workitembiz.RecordHistoryEntry) bool {
			var link workitemmodel.Link
			return item.Type == kind && json.Unmarshal(item.Data, &link) == nil && link == hidden
		}) {
			t.Fatalf("administrator history is missing %s for the restricted edge: %+v", kind, adminHistory)
		}
	}
	assertSameHistory("history after removing a restricted edge")
}
