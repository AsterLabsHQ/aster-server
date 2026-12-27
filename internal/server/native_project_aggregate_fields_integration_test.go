package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestProjectAggregateFieldsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(openViewIntegrationDB(t, ctx))
	crossSpace := repo.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const (
		viewID      = "deliveries"
		aggregateID = "delivery-priority"
		localLink   = "followup"
		crossSlot   = "peer-followup"
	)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "聚合字段")
	must(t, err)
	peer, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "交付空间")
	must(t, err)
	makeChoice := func(id, key string) configmodel.ProjectField {
		return configmodel.ProjectField{ID: id, Key: key, Name: "交付优先级", Kind: "select", Options: []configmodel.Option{{ID: id + "-urgent", Label: "加急"}}}
	}
	firstConfig := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: "request-detail",
				CrossSpaceFields: []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: crossSlot, Name: "对端交付", Contexts: []string{"detail"}}}},
			{ID: "delivery", Key: "delivery", Name: "交付", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "local-priority"}, {FieldID: "alternate"}}},
		},
		Fields:    []configmodel.ProjectField{makeChoice("local-priority", "local-priority"), makeChoice("alternate", "alternate")},
		Relations: []configmodel.Relation{{ID: localLink, Name: "交付", ReverseName: "来源", SourceTypeID: "request", TargetTypeID: "delivery"}},
		Forms: []configmodel.ProjectForm{{ID: "request-detail", Key: "request-detail", Name: "需求详情", TypeID: "request", Context: "detail",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "related", Name: "关联", RelatedViews: []configmodel.ProjectDetailRelatedView{{
				ID: viewID, Name: "交付列表",
				Sources: []configmodel.ProjectDetailRelatedViewSource{
					{ID: "local", Name: "项目内", RelationID: localLink, Direction: "outbound"},
					{ID: "peer", Name: "跨空间", CrossSpaceFieldID: crossSlot},
				},
				Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "aggregate", AggregateFieldID: aggregateID}},
			}}}}},
		}},
		AggregateFields: []configmodel.ProjectAggregateField{{ID: aggregateID, Key: aggregateID, Name: " 交付优先级 ", FieldKind: "select",
			Mappings: []configmodel.ProjectAggregateFieldMapping{
				{TypeID: "delivery", FieldID: "local-priority"},
				{AnchorTypeID: "request", CrossSpaceFieldID: crossSlot, FieldKey: "shared-priority"},
			},
		}},
	}
	firstTemplate := publishViewFixtureTemplate(t, repo, admin, space.ID, firstConfig)
	firstRelease, err := repo.Definition.TemplateRelease(ctx, definitionActorForAPITest(t, admin), firstTemplate.ID, firstTemplate.Revision)
	must(t, err)
	if firstRelease.Definition == nil {
		t.Fatal("the template release has no project definition")
	}
	if firstRelease.Definition.AggregateFields[0].Name != "交付优先级" {
		t.Fatalf("release did not normalize aggregate field: %+v", firstRelease.Definition.AggregateFields)
	}
	peerRelease := publishViewFixtureTemplate(t, repo, admin, peer.ID, configmodel.ProjectDefinition{Revision: 1,
		Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "查看人"}},
		Types: []configmodel.ProjectWorkItemType{{ID: "peer-delivery", Key: "delivery", Name: "交付", RoleIDs: []string{"reviewer"},
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "peer-priority", ReadRoleIDs: []string{"reviewer"}}}}},
		Fields: []configmodel.ProjectField{makeChoice("peer-priority", "shared-priority")},
	})
	source, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "需求项目", SpaceID: space.ID}, firstRelease.Template)
	must(t, err)
	target, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "交付项目", SpaceID: peer.ID}, peerRelease)
	must(t, err)
	grantMember := func(project definitionmodel.Project) {
		t.Helper()
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
		must(t, err)
	}
	grantMember(source)
	grantMember(target)
	create := func(project definitionmodel.Project, typeID, title string, values map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title, Values: values}, "")
		must(t, err)
		return item
	}
	localRows := func(project definitionmodel.Project) (workitemmodel.Record, workitemmodel.Record) {
		t.Helper()
		anchor := create(project, "request", "需求", nil)
		linked := create(project, "delivery", "项目内交付", map[string]json.RawMessage{"local-priority": json.RawMessage(`"local-priority-urgent"`)})
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateLinkInput{RelationID: localLink, SourceID: anchor.ID, TargetID: linked.ID})
		must(t, err)
		return anchor, linked
	}
	anchor, local := localRows(source)
	remote := create(target, "peer-delivery", "跨空间交付", map[string]json.RawMessage{"peer-priority": json.RawMessage(`"peer-priority-urgent"`)})
	linkPeer := func(project definitionmodel.Project, templateID, anchorID string) {
		t.Helper()
		invitation, err := crossSpace.CreateCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), space.ID, crossspacemodel.CreateCrossSpaceRelationInput{
			Name: "交付", ReverseName: "来源", Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "request"},
			Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: peer.ID, ProjectID: target.ID, TypeID: "peer-delivery"},
		})
		must(t, err)
		approved, err := crossSpace.AcceptCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), peer.ID, invitation.ID, invitation.Revision)
		must(t, err)
		_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, notificationCrossSpaceActor(admin), project.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
			Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "request", FieldID: crossSlot, RelationID: approved.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
		})
		must(t, err)
		_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, notificationCrossSpaceActor(admin), project.ID, anchorID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: approved.ID, TargetProjectID: target.ID, TargetRecordID: remote.ID,
		})
		must(t, err)
	}
	linkPeer(source, "", anchor.ID)
	query := workitemfixture.RecordRelatedViewQuery{RecordPageQuery: workitemmodel.RecordPageQuery{Limit: 1}, GroupColumnID: aggregateID,
		Filter: &viewsmodel.RecordQueryFilter{FieldID: aggregateID, Operator: "eq", Value: json.RawMessage(`"加急"`)}}
	memberPage, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, member), source.ID, anchor.ID, viewID, query)
	must(t, err)
	if len(memberPage.Items) != 1 || memberPage.Items[0].RecordID != local.ID || memberPage.Items[0].GroupLabel != "加急" || memberPage.NextCursor != "" {
		t.Fatalf("member aggregate selected a protected peer value or missed a readable value: %+v", memberPage)
	}
	adminPage, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, admin), source.ID, anchor.ID, viewID, query)
	must(t, err)
	if len(adminPage.Items) != 1 || adminPage.NextCursor == "" || adminPage.Items[0].GroupLabel != "加急" {
		t.Fatalf("presented labels under distinct mapping IDs did not share a group: %+v", adminPage)
	}
	continuation := query
	continuation.Cursor = adminPage.NextCursor
	adminSecond, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, admin), source.ID, anchor.ID, viewID, continuation)
	must(t, err)
	if len(adminSecond.Items) != 1 || adminSecond.Items[0].GroupLabel != "加急" || adminSecond.Items[0].RecordID == adminPage.Items[0].RecordID {
		t.Fatalf("aggregated peer and local counterpart did not paginate in the same group: %+v", adminSecond)
	}
	query.Filter = &viewsmodel.RecordQueryFilter{FieldID: aggregateID, Operator: "is_empty"}
	memberEmpty, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, member), source.ID, anchor.ID, viewID, query)
	must(t, err)
	if len(memberEmpty.Items) != 0 {
		t.Fatalf("hidden mapped field matched empty: %+v", memberEmpty)
	}
	form, err := repo.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, member), source.ID, anchor.ID)
	must(t, err)
	if columns := form.DetailLayout.Tabs[0].RelatedViews[0].Columns; len(columns) != 1 || columns[0].Kind != "title" {
		t.Fatalf("detail form exposed an aggregate reference: %+v", columns)
	}
	_, err = repo.WorkItems.Workspace(ctx, workItemActorForAPITest(t, member), source.ID)
	must(t, err)

	updated := *firstRelease.Definition
	savedFields := updated.AggregateFields
	updated.AggregateFields = nil
	_, err = projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), space.ID, updated)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_aggregate_field_reference")
	updated.AggregateFields = slices.Clone(savedFields)
	updated.AggregateFields[0].Mappings = slices.Clone(savedFields[0].Mappings)
	updated.AggregateFields[0].Mappings[0].FieldID = "missing-field"
	_, err = projectfixture.PublishTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), space.ID, updated)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_aggregate_field_mapping")
	updated.AggregateFields[0].Name = "新版优先级"
	updated.AggregateFields[0].Mappings[0].FieldID = "alternate"
	newRelease := publishViewFixtureTemplate(t, repo, admin, space.ID, updated)
	pinned, err := repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, member), source.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(pinned.Columns) != 2 || pinned.Columns[1].Name != "交付优先级" {
		t.Fatalf("published space changed existing project's pinned view: %+v", pinned)
	}
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, source.ID, newRelease)
	must(t, err)
	_, err = repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, admin), source.ID, anchor.ID, viewID, continuation)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	adopted, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, member), source.ID, anchor.ID, viewID, query)
	must(t, err)
	if len(adopted.Items) != 1 || adopted.Items[0].RecordID != local.ID || len(adopted.OperationColumns) != 2 || adopted.OperationColumns[1].Name != "新版优先级" {
		t.Fatalf("adopted release did not resolve its new readable empty mapping: %+v", adopted)
	}

	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{Name: "独立聚合模板", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.SaveProjectTemplateDraftInput{Name: template.Name, DraftRevision: 1, Definition: firstRelease.Definition})
	must(t, err)
	templateRelease, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForAPITest(t, admin), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	templateProject, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "模板项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: templateRelease.Revision})
	must(t, err)
	grantMember(templateProject)
	templateAnchor, templateLocal := localRows(templateProject)
	linkPeer(templateProject, template.ID, templateAnchor.ID)
	templateResult, err := repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, member), templateProject.ID, templateAnchor.ID, viewID, workitemmodel.RecordPageQuery{})
	must(t, err)
	if len(templateResult.Items) != 2 || len(templateResult.Columns) != 2 || templateResult.Columns[1].Name != "交付优先级" ||
		!slices.ContainsFunc(templateResult.Items, func(item workitemfixture.RecordRelatedViewItem) bool {
			return item.RecordID == templateLocal.ID && item.DisplayValues[aggregateID] == "加急"
		}) || !slices.ContainsFunc(templateResult.Items, func(item workitemfixture.RecordRelatedViewItem) bool {
		return item.RecordID == remote.ID && item.Values[aggregateID] == nil
	}) {
		t.Fatalf("independent project did not resolve the template aggregate with row-specific ACL: %+v", templateResult)
	}
	_, err = repo.WorkItems.Workspace(ctx, workItemActorForAPITest(t, member), templateProject.ID)
	must(t, err)
}
