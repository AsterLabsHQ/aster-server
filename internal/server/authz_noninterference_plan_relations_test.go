package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationPlanDeliverableRelationsHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	definition := authzPlanDeliverableRelationDefinition()
	project := authzWorldResult(createDefinedProject(world.ctx, world.definitions, world.adminActor,
		configmodel.CreateProjectInput{Name: "Plan relation observation", SpaceID: world.project.SpaceID}, definition)).require(t)
	authzWorldResult(newDefinitionTestService(world.db, world.identity).SetProjectMember(world.ctx, definitionActorForAPITest(t, world.admin), project.ID, world.editor.MemberID, "editor")).require(t)
	projectPath := "/open/v1/projects/" + project.ID

	createPeer := func(t *testing.T, title, visibility string) workitemmodel.Record {
		t.Helper()
		return authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "artifact", Title: title, Values: map[string]json.RawMessage{"private-artifact": json.RawMessage(visibility)},
		}, "")).require(t)
	}
	visible := createPeer(t, "Readable artifact", "false")
	hidden := createPeer(t, "Unreadable artifact", "true")
	world.http.expectProblem(http.MethodGet, projectPath+"/records/"+hidden.ID, world.reader, nil,
		http.StatusNotFound, "record_not_found")

	for _, port := range definition.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Relations {
		t.Run(port.Direction, func(t *testing.T) {
			root := authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: "delivery", Title: "Delivery plan",
				RoleAssignments: map[string][]string{"planner": {world.editor.MemberID}},
			}, "")).require(t)
			path := projectPath + "/records/" + root.ID + "/plan"
			addLink := func(peer workitemmodel.Record) {
				t.Helper()
				link := workitemmodel.Link{RelationID: port.RelationID, SourceID: root.ID, TargetID: peer.ID}
				if port.Direction == "inbound" {
					link.SourceID, link.TargetID = link.TargetID, link.SourceID
				}
				authzWorldResult(world.workItems.CreateLink(world.ctx, workItemActorForAPITest(t, world.admin), project.ID, link)).require(t)
			}
			checkPlan := func(label, auth string, peers ...workitemmodel.Record) []testworld.Response {
				t.Helper()
				pages := captureAuthzWorld(t, label, world.get(auth, path), http.StatusOK, 1)
				relation := authzPlanDeliverableRelation(t, pages[0].Body, root.ID, port)
				if relation.TargetTypeID != "artifact" || len(relation.Targets) != len(peers) {
					t.Fatalf("%s: wrong target type or number of visible endpoints: %+v", label, relation)
				}
				for _, peer := range peers {
					if !slices.ContainsFunc(relation.Targets, func(endpoint crossspacemodel.RecordLinkEndpoint) bool {
						return endpoint.ID == peer.ID && endpoint.Title == peer.Title && endpoint.TypeID == peer.TypeID
					}) {
						t.Fatalf("%s: missing visible endpoint %s in %+v", label, peer.ID, relation)
					}
				}
				return pages
			}

			addLink(visible)
			before := checkPlan("editor with only readable peer linked", world.reader, visible)
			checkPlan("owner with only readable peer linked", world.owner, visible)

			// Adding a relation edge leaves the source and target record
			// revisions unchanged. The second peer already existed in both worlds.
			addLink(hidden)
			checkPlan("owner sees both linked peers", world.owner, visible, hidden)
			after := checkPlan("editor still sees the same readable peer", world.reader, visible)
			if err := testworld.Equal(before, after); err != nil {
				t.Fatalf("adding an unreadable peer changed the plan response: %v", err)
			}
		})
	}
}

func authzPlanDeliverableRelation(t *testing.T, body []byte, rootID string, port configmodel.ProjectPlanDeliverableRelation) planningbiz.RecordPlanDeliverableRelation {
	t.Helper()
	var plan planningbiz.RecordPlan
	if err := json.Unmarshal(body, &plan); err != nil {
		t.Fatalf("decode plan: %v", err)
	}
	for _, row := range plan.Rows {
		if row.Kind != "node" || row.ID != "node:"+rootID+":deliver" || row.PlanDeliverables == nil {
			continue
		}
		for _, relation := range row.PlanDeliverables.Relations {
			if relation.ProjectPlanDeliverableRelation == port {
				return relation
			}
		}
	}
	t.Fatalf("configured relation %s is missing from the plan: %s", port.RelationID, body)
	return planningbiz.RecordPlanDeliverableRelation{}
}

func authzPlanDeliverableRelationDefinition() configmodel.ProjectDefinition {
	const forward, reverse = "deliver-artifact", "artifact-for-delivery"
	return configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "delivery", Key: "delivery", Name: "Delivery", RoleIDs: []string{"planner"},
				WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"},
			{ID: "artifact", Key: "artifact", Name: "Artifact",
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "private-artifact"}},
				VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "private-artifacts", Name: "Restrict private artifacts",
					Match: "all", Participants: true, Conditions: []configmodel.WorkItemVisibilityCondition{{
						FieldID: "private-artifact", Operator: "equals", Value: json.RawMessage("true"),
					}},
				}}},
		},
		Fields: []configmodel.ProjectField{{ID: "private-artifact", Key: "private-artifact", Name: "Private artifact", Kind: "boolean"}},
		Roles:  []configmodel.ProjectRoleDefinition{{ID: "planner", Key: "planner", Name: "Delivery planner"}},
		Relations: []configmodel.Relation{
			{ID: forward, Name: "Deliverables", ReverseName: "Delivery", SourceTypeID: "delivery", TargetTypeID: "artifact"},
			{ID: reverse, Name: "Delivery", ReverseName: "Incoming deliverables", SourceTypeID: "artifact", TargetTypeID: "delivery"},
		},
		Workflows: []configmodel.ProjectWorkflow{{
			ID: "delivery-flow", Key: "delivery-flow", Name: "Delivery workflow", InitialStatusID: "queued",
			Statuses: []configmodel.WorkflowStatus{
				{ID: "queued", Name: "Queued", Category: "todo"},
				{ID: "running", Name: "Running", Category: "in_progress"},
				{ID: "done", Name: "Done", Category: "done"},
			},
			NodeFlow: &configmodel.ProjectNodeFlow{
				StartNodeID: "deliver", InProgressStatusID: "running", CompletedStatusID: "done",
				PlanDraftPermissions: &configmodel.ProjectPlanDraftPermissions{EditRoleIDs: []string{"planner"}},
				Nodes: []configmodel.ProjectWorkflowNode{{
					ID: "deliver", Name: "Deliver", Completion: "any", RoleIDs: []string{"planner"},
					PlanDeliverables: &configmodel.ProjectPlanDeliverables{Relations: []configmodel.ProjectPlanDeliverableRelation{
						{RelationID: forward, Direction: "outbound"},
						{RelationID: reverse, Direction: "inbound"},
					}},
				}},
			},
		}},
	}
}
