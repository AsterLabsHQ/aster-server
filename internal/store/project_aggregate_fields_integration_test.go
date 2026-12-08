package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestProjectAggregateFieldsOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.AttachCrossSpaceForTest(newDefinitionTestStore(openProjectModelTestDB(t, ctx)))
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const (
		viewID      = "deliveries"
		aggregateID = "delivery-priority"
		localLink   = "followup"
		crossSlot   = "peer-followup"
	)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "聚合字段")
	must(t, err)
	peer, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "交付空间")
	must(t, err)
	makeChoice := func(id, key string) store.ProjectField {
		return store.ProjectField{ID: id, Key: key, Name: "交付优先级", Kind: "select", Options: []store.Option{{ID: id + "-urgent", Label: "加急"}}}
	}
	firstConfig := store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: "request-detail",
				CrossSpaceFields: []store.ProjectCrossSpaceFieldDefinition{{ID: crossSlot, Name: "对端交付", Contexts: []string{"detail"}}}},
			{ID: "delivery", Key: "delivery", Name: "交付", FieldBindings: []store.ProjectFieldBinding{{FieldID: "local-priority"}, {FieldID: "alternate"}}},
		},
		Fields:    []store.ProjectField{makeChoice("local-priority", "local-priority"), makeChoice("alternate", "alternate")},
		Relations: []store.Relation{{ID: localLink, Name: "交付", ReverseName: "来源", SourceTypeID: "request", TargetTypeID: "delivery"}},
		Forms: []store.ProjectForm{{ID: "request-detail", Key: "request-detail", Name: "需求详情", TypeID: "request", Context: "detail",
			DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "related", Name: "关联", RelatedViews: []store.ProjectDetailRelatedView{{
				ID: viewID, Name: "交付列表",
				Sources: []store.ProjectDetailRelatedViewSource{
					{ID: "local", Name: "项目内", RelationID: localLink, Direction: "outbound"},
					{ID: "peer", Name: "跨空间", CrossSpaceFieldID: crossSlot},
				},
				Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "aggregate", AggregateFieldID: aggregateID}},
			}}}}},
		}},
		AggregateFields: []store.ProjectAggregateField{{ID: aggregateID, Key: aggregateID, Name: " 交付优先级 ", FieldKind: "select",
			Mappings: []store.ProjectAggregateFieldMapping{
				{TypeID: "delivery", FieldID: "local-priority"},
				{AnchorTypeID: "request", CrossSpaceFieldID: crossSlot, FieldKey: "shared-priority"},
			},
		}},
	}
	firstRelease := publishDefinitionFixture(t, repo, admin, space.ID, firstConfig)
	if firstRelease.Configuration.AggregateFields[0].Name != "交付优先级" {
		t.Fatalf("release did not normalize aggregate field: %+v", firstRelease.Configuration.AggregateFields)
	}
	peerRelease := publishDefinitionFixture(t, repo, admin, peer.ID, store.ProjectDefinition{Revision: 1,
		Roles: []store.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "查看人"}},
		Types: []store.ProjectWorkItemType{{ID: "peer-delivery", Key: "delivery", Name: "交付", RoleIDs: []string{"reviewer"},
			FieldBindings: []store.ProjectFieldBinding{{FieldID: "peer-priority", ReadRoleIDs: []string{"reviewer"}}}}},
		Fields: []store.ProjectField{makeChoice("peer-priority", "shared-priority")},
	})
	source, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "需求项目", SpaceID: space.ID}, firstRelease.Revision)
	must(t, err)
	target, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "交付项目", SpaceID: peer.ID}, peerRelease.Revision)
	must(t, err)
	grantMember := func(project store.Project) {
		t.Helper()
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "viewer")
		must(t, err)
	}
	grantMember(source)
	grantMember(target)
	create := func(project store.Project, typeID, title string, values map[string]json.RawMessage) store.Record {
		t.Helper()
		item, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: typeID, Title: title, Values: values}, "")
		must(t, err)
		return item
	}
	localRows := func(project store.Project) (store.Record, store.Record) {
		t.Helper()
		anchor := create(project, "request", "需求", nil)
		linked := create(project, "delivery", "项目内交付", map[string]json.RawMessage{"local-priority": json.RawMessage(`"local-priority-urgent"`)})
		_, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.CreateLinkInput{RelationID: localLink, SourceID: anchor.ID, TargetID: linked.ID})
		must(t, err)
		return anchor, linked
	}
	anchor, local := localRows(source)
	remote := create(target, "peer-delivery", "跨空间交付", map[string]json.RawMessage{"peer-priority": json.RawMessage(`"peer-priority-urgent"`)})
	linkPeer := func(project store.Project, templateID, anchorID string) {
		t.Helper()
		invitation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), space.ID, store.CreateCrossSpaceRelationInput{
			Name: "交付", ReverseName: "来源", Source: store.CrossSpaceRelationEndpoint{SpaceID: space.ID, ProjectID: project.ID, TypeID: "request"},
			Target: store.CrossSpaceRelationEndpoint{SpaceID: peer.ID, ProjectID: target.ID, TypeID: "peer-delivery"},
		})
		must(t, err)
		approved, err := crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), peer.ID, invitation.ID, invitation.Revision)
		must(t, err)
		_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), project.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
			Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "request", FieldID: crossSlot, RelationID: approved.ID}},
		})
		must(t, err)
		_, err = crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(admin), project.ID, anchorID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: approved.ID, TargetProjectID: target.ID, TargetRecordID: remote.ID,
		})
		must(t, err)
	}
	linkPeer(source, "", anchor.ID)
	query := workitemfixture.RecordRelatedViewQuery{RecordPageQuery: store.RecordPageQuery{Limit: 1}, GroupColumnID: aggregateID,
		Filter: &store.RecordQueryFilter{FieldID: aggregateID, Operator: "eq", Value: json.RawMessage(`"加急"`)}}
	memberPage, err := workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(member), source.ID, anchor.ID, viewID, query)
	must(t, err)
	if len(memberPage.Items) != 1 || memberPage.Items[0].RecordID != local.ID || memberPage.Items[0].GroupLabel != "加急" || memberPage.NextCursor != "" {
		t.Fatalf("member aggregate selected a protected peer value or missed a readable value: %+v", memberPage)
	}
	adminPage, err := workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(admin), source.ID, anchor.ID, viewID, query)
	must(t, err)
	if len(adminPage.Items) != 1 || adminPage.NextCursor == "" || adminPage.Items[0].GroupLabel != "加急" {
		t.Fatalf("presented labels under distinct mapping IDs did not share a group: %+v", adminPage)
	}
	continuation := query
	continuation.Cursor = adminPage.NextCursor
	adminSecond, err := workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(admin), source.ID, anchor.ID, viewID, continuation)
	must(t, err)
	if len(adminSecond.Items) != 1 || adminSecond.Items[0].GroupLabel != "加急" || adminSecond.Items[0].RecordID == adminPage.Items[0].RecordID {
		t.Fatalf("aggregated peer and local counterpart did not paginate in the same group: %+v", adminSecond)
	}
	query.Filter = &store.RecordQueryFilter{FieldID: aggregateID, Operator: "is_empty"}
	memberEmpty, err := workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(member), source.ID, anchor.ID, viewID, query)
	must(t, err)
	if len(memberEmpty.Items) != 0 {
		t.Fatalf("hidden mapped field matched empty: %+v", memberEmpty)
	}
	form, err := readWorkItemRecordDetailForm(repo, ctx, member, source.ID, anchor.ID)
	must(t, err)
	if columns := form.DetailLayout.Tabs[0].RelatedViews[0].Columns; len(columns) != 1 || columns[0].Kind != "title" {
		t.Fatalf("detail form exposed an aggregate reference: %+v", columns)
	}
	_, err = readWorkItemWorkspace(repo, ctx, member, source.ID)
	must(t, err)

	updated := firstRelease.Configuration
	savedFields := updated.AggregateFields
	updated.AggregateFields = nil
	_, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, updated)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_aggregate_field_reference")
	updated.AggregateFields = slices.Clone(savedFields)
	updated.AggregateFields[0].Mappings = slices.Clone(savedFields[0].Mappings)
	updated.AggregateFields[0].Mappings[0].FieldID = "missing-field"
	broken, err := saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, updated)
	must(t, err)
	_, err = publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, broken.Revision)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_project_aggregate_field_mapping")
	updated.Revision = broken.Revision
	updated.AggregateFields[0].Name = "新版优先级"
	updated.AggregateFields[0].Mappings[0].FieldID = "alternate"
	newRelease := publishDefinitionFixture(t, repo, admin, space.ID, updated)
	pinned, err := workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(member), source.ID, anchor.ID, viewID, store.RecordPageQuery{})
	must(t, err)
	if len(pinned.Columns) != 2 || pinned.Columns[1].Name != "交付优先级" {
		t.Fatalf("published space changed existing project's pinned view: %+v", pinned)
	}
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, source.ID, pinned.ConfigRevision, newRelease.Revision)
	must(t, err)
	_, err = workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(admin), source.ID, anchor.ID, viewID, continuation)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	adopted, err := workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(member), source.ID, anchor.ID, viewID, query)
	must(t, err)
	if len(adopted.Items) != 1 || adopted.Items[0].RecordID != local.ID || len(adopted.OperationColumns) != 2 || adopted.OperationColumns[1].Name != "新版优先级" {
		t.Fatalf("adopted release did not resolve its new readable empty mapping: %+v", adopted)
	}

	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{Name: "独立聚合模板", SpaceID: space.ID, DraftOnly: true})
	must(t, err)
	draft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.SaveProjectTemplateDraftInput{Name: template.Name, DraftRevision: 1, Definition: &firstRelease.Configuration})
	must(t, err)
	templateRelease, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(admin), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	templateProject, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "模板项目", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: templateRelease.Revision})
	must(t, err)
	grantMember(templateProject)
	templateAnchor, templateLocal := localRows(templateProject)
	linkPeer(templateProject, template.ID, templateAnchor.ID)
	templateResult, err := workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(member), templateProject.ID, templateAnchor.ID, viewID, store.RecordPageQuery{})
	must(t, err)
	if len(templateResult.Items) != 2 || len(templateResult.Columns) != 2 || templateResult.Columns[1].Name != "交付优先级" ||
		!slices.ContainsFunc(templateResult.Items, func(item workitemfixture.RecordRelatedViewItem) bool {
			return item.RecordID == templateLocal.ID && item.DisplayValues[aggregateID] == "加急"
		}) || !slices.ContainsFunc(templateResult.Items, func(item workitemfixture.RecordRelatedViewItem) bool {
		return item.RecordID == remote.ID && item.Values[aggregateID] == nil
	}) {
		t.Fatalf("independent project did not resolve the template aggregate with row-specific ACL: %+v", templateResult)
	}
	_, err = readWorkItemWorkspace(repo, ctx, member, templateProject.ID)
	must(t, err)
}
