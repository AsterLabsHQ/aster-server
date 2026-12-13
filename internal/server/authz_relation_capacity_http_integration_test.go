package server_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationBoundedLinkCreateHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	one := 1
	const outbound, inbound, unlimited = "capacity-source", "capacity-target", "capacity-unlimited"
	draft := authzWorldResult(world.definitions.ProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID)).require(t)
	definition := draft.Configuration
	definition.Relations = append(definition.Relations,
		configmodel.Relation{ID: outbound, Name: "单目标关联", ReverseName: "来源", SourceTypeID: "ticket-world", TargetTypeID: "ticket-world", SourceMax: &one},
		configmodel.Relation{ID: inbound, Name: "去向", ReverseName: "单来源关联", SourceTypeID: "ticket-world", TargetTypeID: "ticket-world", TargetMax: &one},
		configmodel.Relation{ID: unlimited, Name: "普通关联", ReverseName: "关联来源", SourceTypeID: "ticket-world", TargetTypeID: "ticket-world"},
	)
	draft = authzWorldResult(world.definitions.SaveProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.SaveProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition})).require(t)
	authzWorldResult(world.definitions.PublishProjectDefinitionDraft(world.ctx, world.adminActor, world.project.ID,
		configmodel.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})).require(t)

	projectPath := "/open/v1/projects/" + world.project.ID
	path := projectPath + "/links"
	for _, test := range []struct {
		relation  string
		direction string
	}{
		{outbound, "outbound"},
		{inbound, "inbound"},
	} {
		t.Run(test.direction, func(t *testing.T) {
			world := world
			world.http.t = t
			anchor := world.ticket("公开关联锚点", "", "1", false)
			peer := world.ticket("公开候选工作项", "", "2", false)
			concealed := world.ticket("受限工作项", "", "3", true)
			linkFor := func(relation, peerID string) workitemmodel.Link {
				link := workitemmodel.Link{RelationID: relation, SourceID: anchor.ID, TargetID: peerID}
				if test.direction == "inbound" {
					link.SourceID, link.TargetID = link.TargetID, link.SourceID
				}
				return link
			}
			attempt := linkFor(test.relation, peer.ID)
			hiddenLink := linkFor(test.relation, concealed.ID)
			world.http.request(http.MethodGet, projectPath+"/records/"+anchor.ID, world.reader, nil, http.StatusOK)
			world.http.request(http.MethodGet, projectPath+"/records/"+peer.ID, world.reader, nil, http.StatusOK)
			world.http.expectProblem(http.MethodGet, projectPath+"/records/"+concealed.ID, world.reader, nil, http.StatusNotFound, "record_not_found")
			world.http.request(http.MethodPost, path, world.reader, linkFor(unlimited, peer.ID), http.StatusCreated)

			query := world.query(http.MethodPost, world.reader, "", func(string) (string, any) { return path, attempt })
			captureCreate := func() []testworld.Response {
				t.Helper()
				pages, err := testworld.Capture(query)
				if err != nil || len(pages) != 1 {
					t.Fatalf("expected one bounded link creation response, got %d: %v", len(pages), err)
				}
				return pages
			}
			before := captureCreate()
			switch before[0].Status {
			case http.StatusCreated:
				// Restore the empty position before adding the protected edge.
				attemptPath := path + "/" + attempt.RelationID + "/" + attempt.SourceID + "/" + attempt.TargetID
				world.http.request(http.MethodDelete, attemptPath, world.owner, nil, http.StatusNoContent)
			case http.StatusForbidden:
				// Complete occupancy can be required in both worlds.
			default:
				t.Fatalf("unexpected empty-position response: HTTP %d %s", before[0].Status, before[0].Body)
			}

			listPath := projectPath + "/records/" + anchor.ID + "/links?relationId=" + test.relation + "&direction=" + test.direction
			listQuery := world.get(world.reader, listPath)
			without := captureAuthzWorld(t, "editor link list with an empty position", listQuery, http.StatusOK, 1)
			world.http.request(http.MethodPost, path, world.owner, hiddenLink, http.StatusCreated)
			with := captureAuthzWorld(t, "editor link list with a protected position", listQuery, http.StatusOK, 1)
			if err := testworld.Equal(without, with); err != nil {
				t.Fatalf("fixture changed observable links: %v", err)
			}
			admin := configurationHTTPDecode[recordLinkHTTPPage](world.http, http.MethodGet, listPath, world.owner, nil, http.StatusOK)
			if len(admin.Items) != 1 || admin.Items[0].Link != hiddenLink {
				t.Fatalf("administrator must see the protected edge occupying the position: %+v", admin.Items)
			}
			world.http.expectProblem(http.MethodPost, path, world.owner, attempt, http.StatusConflict, "relation_limit")

			after := captureCreate()
			if err := testworld.Equal(before, after); err != nil {
				t.Fatalf("hidden occupancy changed bounded link creation: empty HTTP %d %s, occupied HTTP %d %s (%v)",
					before[0].Status, before[0].Body, after[0].Status, after[0].Body, err)
			}
		})
	}
}
