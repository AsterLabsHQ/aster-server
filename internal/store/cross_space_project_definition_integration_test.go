package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceProjectOwnedDefinitionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	targetAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	spaceOnly := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	newSpace := func(name string) store.Space {
		t.Helper()
		space, err := repo.CreateSpace(ctx, owner, name)
		must(t, err)
		return space
	}
	sourceSpace, targetSpace := newSpace("来源空间"), newSpace("接收空间")
	local := func(space store.Space, name string, withField bool) store.Project {
		t.Helper()
		project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID})
		must(t, err)
		draft, err := repo.ProjectDefinitionDraft(ctx, owner, project.ID)
		must(t, err)
		definition := sampleSpaceConfiguration()
		if withField {
			definition.Types[0].CrossSpaceFields = []store.SpaceCrossSpaceField{{ID: "handoff", Name: "交付对端", Contexts: []string{"create", "detail"}, WorkflowIDs: []string{"regular"}}}
		}
		draft, err = repo.SaveProjectDefinitionDraft(ctx, owner, project.ID, store.SaveProjectDefinitionDraftInput{
			Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition,
		})
		must(t, err)
		result, err := repo.PublishProjectDefinitionDraft(ctx, owner, project.ID, store.PublishProjectDefinitionDraftInput{Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision})
		must(t, err)
		assertProjectDefinitionOwner(t, result.DefinitionSource, project.ID)
		return project
	}
	source := local(sourceSpace, "来源项目自有定义", true)
	target := local(targetSpace, "明示授权的项目", false)
	sibling := local(targetSpace, "工作项类型和流程标识相同的项目", false)
	sharedDefinition := sampleSpaceConfiguration()
	sharedDefinition.Revision = 1
	sharedRelease := publishAccessPolicyRelease(t, repo, owner, targetSpace.ID, sharedDefinition)
	shared, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{Name: "采用空间定义的同空间项目", SpaceID: targetSpace.ID, SpaceReleaseRevision: sharedRelease.Revision})
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, sourceSpace.ID, spaceOnly.MemberID, "admin")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, targetSpace.ID, spaceOnly.MemberID, "member")
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, source.ID, spaceOnly.MemberID, "editor")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, sourceSpace.ID, targetAdmin.MemberID, "member")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, targetSpace.ID, targetAdmin.MemberID, "admin")
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, target.ID, targetAdmin.MemberID, "editor")
	must(t, err)

	input := store.CreateCrossSpaceRelationInput{Name: "明确两端项目的交付关系", ReverseName: "上游记录",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: sourceSpace.ID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: targetSpace.ID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	}
	invalid := input
	invalid.Target.TemplateID = "also-template"
	_, err = repo.CreateCrossSpaceRelation(ctx, owner, sourceSpace.ID, invalid)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_relation_endpoint")
	invalid = input
	invalid.Target.ProjectID = shared.ID
	_, err = repo.CreateCrossSpaceRelation(ctx, owner, sourceSpace.ID, invalid)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_relation_definition_not_found")
	_, err = repo.CreateCrossSpaceRelation(ctx, spaceOnly, sourceSpace.ID, input)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.SetProjectMember(ctx, owner, source.ID, spaceOnly.MemberID, "admin")
	must(t, err)
	_, err = repo.CreateCrossSpaceRelation(ctx, spaceOnly, sourceSpace.ID, input)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_relation_definition_not_found")
	_, err = repo.SetProjectMember(ctx, owner, target.ID, spaceOnly.MemberID, "viewer")
	must(t, err)
	relation, err := repo.CreateCrossSpaceRelation(ctx, spaceOnly, sourceSpace.ID, input)
	must(t, err)
	if relation.State != "pending" || relation.Source.ProjectID != source.ID || relation.Target.ProjectID != target.ID {
		t.Fatalf("proposal did not save both exact project endpoints: %+v", relation)
	}
	_, err = repo.DeleteProject(ctx, owner, source.ID, 1)
	requireDomainError(t, err, http.StatusConflict, "project_has_cross_space_relations")
	create := func(project store.Project, title, workflow string) store.Record {
		t.Helper()
		item, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{TypeID: "bug", Title: title, WorkflowID: workflow}, "")
		must(t, err)
		return item
	}
	anchor := create(source, "来源记录", "regular")
	peer := create(target, "已授权项目记录", "regular")
	wrongProject := create(sibling, "相同定义标识的同空间记录", "regular")
	wrongWorkflow := create(target, "不在同意范围内的流程", "hotfix")
	create(shared, "空间定义记录", "regular")
	connect := func(project store.Project, peer store.Record, guard *store.CrossSpaceFieldLinkGuard) (store.CrossSpaceRecordLink, error) {
		t.Helper()
		return repo.CreateCrossSpaceRecordLink(ctx, owner, source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: project.ID, TargetRecordID: peer.ID, Field: guard,
		})
	}
	_, err = connect(target, peer, nil)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = repo.AcceptCrossSpaceRelation(ctx, targetAdmin, targetSpace.ID, relation.ID, relation.Revision)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.SetProjectMember(ctx, owner, target.ID, targetAdmin.MemberID, "admin")
	must(t, err)
	relation, err = repo.AcceptCrossSpaceRelation(ctx, targetAdmin, targetSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	if relation.State != "active" || relation.Source.ProjectID != source.ID || relation.Target.ProjectID != target.ID {
		t.Fatalf("acceptance lost the approved project scope: %+v", relation)
	}
	_, err = repo.DeleteProject(ctx, owner, target.ID, 1)
	requireDomainError(t, err, http.StatusConflict, "project_has_cross_space_relations")
	must(t, repo.RemoveProjectMember(ctx, owner, target.ID, spaceOnly.MemberID))
	_, err = repo.SetProjectMember(ctx, owner, source.ID, spaceOnly.MemberID, "editor")
	must(t, err)
	_, err = repo.SetCrossSpaceFlowGrant(ctx, spaceOnly, sourceSpace.ID, relation.ID, store.CrossSpaceSyncSourceToTarget,
		store.CrossSpaceFlowGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}})
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	assertCandidates := func(recordIDs ...string) {
		t.Helper()
		page, err := repo.ListCrossSpaceLinkCandidates(ctx, owner, source.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{RelationID: relation.ID})
		must(t, err)
		var ids []string
		for _, item := range page.Items {
			if item.ProjectID != target.ID {
				t.Fatalf("candidate was read from a sibling project: %+v", item)
			}
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		slices.Sort(recordIDs)
		if !slices.Equal(ids, recordIDs) {
			t.Fatalf("unexpected project-owned relation candidates: got %v want %v", ids, recordIDs)
		}
	}
	assertCandidates(peer.ID)
	for _, rejected := range []struct {
		project store.Project
		record  store.Record
	}{{sibling, wrongProject}, {target, wrongWorkflow}} {
		_, err := connect(rejected.project, rejected.record, nil)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_link_endpoint")
	}
	siblingLinks, err := repo.ListCrossSpaceRecordLinks(ctx, owner, sibling.ID, wrongProject.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(siblingLinks.Items)+len(siblingLinks.Relations) != 0 {
		t.Fatalf("same-space sibling received an ungranted relation: %+v", siblingLinks)
	}

	binding, err := repo.ReplaceProjectCrossSpaceFieldBindings(ctx, owner, source.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "handoff", RelationID: relation.ID}},
	})
	must(t, err)
	_, err = repo.SetProjectMember(ctx, owner, source.ID, spaceOnly.MemberID, "admin")
	must(t, err)
	peerSchema, err := repo.ProjectCrossSpaceFieldBindings(ctx, spaceOnly, source.ID)
	must(t, err)
	if len(peerSchema.Options) != 1 || peerSchema.Options[0].RelationID != relation.ID || len(peerSchema.Options[0].CandidateFields) != 0 {
		t.Fatalf("approved relation exposed its remote schema without peer project access: %+v", peerSchema.Options)
	}
	_, err = repo.SetProjectMember(ctx, owner, target.ID, spaceOnly.MemberID, "viewer")
	must(t, err)
	peerSchema, err = repo.ProjectCrossSpaceFieldBindings(ctx, spaceOnly, source.ID)
	must(t, err)
	if len(peerSchema.Options) != 1 || !slices.ContainsFunc(peerSchema.Options[0].CandidateFields, func(field store.CrossSpaceCandidateField) bool {
		return field.ID == "priority"
	}) {
		t.Fatalf("peer viewer could not read a supported candidate field: %+v", peerSchema.Options)
	}
	fieldCandidates, err := repo.CrossSpaceFieldCandidates(ctx, owner, source.ID, "bug", "handoff", store.CrossSpaceFieldCandidateQueryInput{WorkflowID: "regular"})
	must(t, err)
	if len(fieldCandidates.Items) != 1 || fieldCandidates.Items[0].ID != peer.ID || fieldCandidates.Items[0].ProjectID != target.ID {
		t.Fatalf("project-owned field candidates exceeded the grant: %+v", fieldCandidates)
	}
	detail, err := repo.RecordDetailForm(ctx, owner, source.ID, anchor.ID)
	must(t, err)
	if len(detail.CrossSpaceFields) != 1 || detail.CrossSpaceFields[0].ReadOnly || detail.CrossSpaceFields[0].RelationID != relation.ID {
		t.Fatalf("approved cross-space field was not enabled: %+v", detail.CrossSpaceFields)
	}
	guard := &store.CrossSpaceFieldLinkGuard{FieldID: "handoff", ExpectedConfigRevision: detail.ConfigRevision,
		ExpectedCrossSpaceFieldBindingsRevision: binding.Revision}

	credential := installLinkTestApplication(t, repo, owner, source, "自有定义的跨空间事件", "viewer",
		[]string{store.ApplicationScopeEventsRead, store.ApplicationScopeEventsManage})
	for _, granted := range []store.Project{target, sibling} {
		_, err := repo.SetApplicationProjectGrant(ctx, owner, credential.Installation.ID, granted.ID, "viewer")
		must(t, err)
	}
	customer := issueEventTestPrincipal(t, repo, credential, nil)
	const linkedEventType = "work_item.cross_space_linked"
	subscribe := func(project store.Project) store.EventSubscription {
		t.Helper()
		subscription, err := repo.CreateEventSubscription(ctx, customer, store.CreateEventSubscriptionInput{
			InstallationID: customer.InstallationID, ProjectID: project.ID, EventTypes: []string{linkedEventType},
		})
		must(t, err)
		return subscription
	}
	sourceFeed, targetFeed, siblingFeed := subscribe(source), subscribe(target), subscribe(sibling)
	first, err := connect(target, peer, guard)
	must(t, err)
	var exactPath, allPaths, legacyPaths int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE mediator_project_id=$8 AND mediator_record_id=$9), count(*),
		(SELECT count(*) FROM cross_space_candidate_path_mediators($1,$2,$3,$4,$5,$6,'',$7,NULL::jsonb,false))
		FROM cross_space_candidate_path_mediators($1,$2,$3,$4,$5,$6,'',$3,$7,NULL::jsonb,false)`,
		owner.TenantID, relation.ID, source.ID, anchor.ID, source.SpaceID, anchor.TypeID, anchor.WorkflowID, target.ID, peer.ID).
		Scan(&exactPath, &allPaths, &legacyPaths))
	if exactPath != 1 || allPaths != 1 || legacyPaths != 0 {
		t.Fatalf("candidate path accepted the wrong definition or legacy scope: exact=%d total=%d legacy=%d", exactPath, allPaths, legacyPaths)
	}
	inbound, err := repo.ListCrossSpaceRecordLinks(ctx, owner, target.ID, peer.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(inbound.Items) != 1 || inbound.Items[0].ID != first.ID || inbound.Items[0].Direction != "inbound" || inbound.Items[0].Record.ProjectID != source.ID {
		t.Fatalf("exact project relation failed to expose the valid inbound edge: %+v", inbound)
	}

	// A compatible project-local publication preserves the consent while older
	// work items still read the pinned definition they were created under.
	targetDraft, err := repo.ProjectDefinitionDraft(ctx, owner, target.ID)
	must(t, err)
	targetDraft.Configuration.Types[0].Name = "接收项目更新缺陷名称"
	targetDraft, err = repo.SaveProjectDefinitionDraft(ctx, owner, target.ID, store.SaveProjectDefinitionDraftInput{
		Revision: targetDraft.Revision, BaseProjectRevision: targetDraft.BaseProjectRevision, Configuration: targetDraft.Configuration,
	})
	must(t, err)
	latest, err := repo.PublishProjectDefinitionDraft(ctx, owner, target.ID, store.PublishProjectDefinitionDraftInput{
		Revision: targetDraft.Revision, BaseProjectRevision: targetDraft.BaseProjectRevision,
	})
	must(t, err)
	newPeer := create(target, "在新自有定义下创建的目标", "regular")
	assertProjectDefinitionOwner(t, newPeer.DefinitionSource, target.ID)
	if newPeer.DefinitionSource.ProjectRevision != latest.DefinitionSource.ProjectRevision || peer.DefinitionSource.ProjectRevision == newPeer.DefinitionSource.ProjectRevision {
		t.Fatalf("fixture did not create old and new pinned counterparts: old=%+v new=%+v", peer.DefinitionSource, newPeer.DefinitionSource)
	}
	assertCandidates(peer.ID, newPeer.ID)
	second, err := connect(target, newPeer, guard)
	must(t, err)
	projection := func(subscription store.EventSubscription, projectID string, links ...store.CrossSpaceRecordLink) {
		t.Helper()
		page, err := repo.EventSubscriptionEvents(ctx, customer, subscription.ID, store.EventFeedQuery{})
		must(t, err)
		if len(page.Items) != len(links) || page.HasMore {
			t.Fatalf("unexpected customer event visibility for project %s: %+v", projectID, page)
		}
		for index, link := range links {
			assertCrossSpaceCustomerEvent(t, page.Items[index], projectID, linkedEventType, link)
		}
	}
	projection(sourceFeed, source.ID, first, second)
	projection(targetFeed, target.ID, first, second)
	projection(siblingFeed, sibling.ID)
	_, err = repo.AdoptProjectSpaceRelease(ctx, owner, target.ID, latest.Revision, sharedRelease.Revision)
	requireDomainError(t, err, http.StatusConflict, "project_definition_cross_space_endpoint_in_use")

	targetDraft, err = repo.ProjectDefinitionDraft(ctx, owner, target.ID)
	must(t, err)
	targetDraft.Configuration.Types[0].WorkflowIDs = []string{"hotfix"}
	targetDraft.Configuration.Types[0].DefaultWorkflowID = "hotfix"
	targetDraft, err = repo.SaveProjectDefinitionDraft(ctx, owner, target.ID, store.SaveProjectDefinitionDraftInput{
		Revision: targetDraft.Revision, BaseProjectRevision: targetDraft.BaseProjectRevision, Configuration: targetDraft.Configuration,
	})
	must(t, err)
	_, err = repo.PublishProjectDefinitionDraft(ctx, owner, target.ID, store.PublishProjectDefinitionDraftInput{
		Revision: targetDraft.Revision, BaseProjectRevision: targetDraft.BaseProjectRevision,
	})
	requireDomainError(t, err, http.StatusConflict, "project_definition_cross_space_endpoint_in_use")

	_, err = repo.SetProjectMember(ctx, owner, target.ID, targetAdmin.MemberID, "editor")
	must(t, err)
	_, err = repo.RevokeCrossSpaceRelation(ctx, targetAdmin, targetSpace.ID, relation.ID, relation.Revision)
	must(t, err)
	projection(sourceFeed, source.ID)
	projection(targetFeed, target.ID)
	projection(siblingFeed, sibling.ID)
	hidden, err := repo.ListCrossSpaceRecordLinks(ctx, owner, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(hidden.Items)+len(hidden.Relations) != 0 {
		t.Fatalf("revocation leaked links or candidate access: %+v", hidden)
	}
	_, err = repo.ListCrossSpaceLinkCandidates(ctx, owner, source.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{RelationID: relation.ID})
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	var retainedEvents, retainedLinks int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND event_type='work_item.cross_space_linked' AND payload #>> '{data,relationId}'=$2),
		(SELECT count(*) FROM cross_space_record_links WHERE tenant_id=$1 AND relation_id=$2)`, owner.TenantID, relation.ID).
		Scan(&retainedEvents, &retainedLinks))
	if retainedEvents != 4 || retainedLinks != 2 {
		t.Fatalf("revoking visibility deleted retained history: events=%d links=%d", retainedEvents, retainedLinks)
	}
	afterRevoke, err := repo.PublishProjectDefinitionDraft(ctx, owner, target.ID, store.PublishProjectDefinitionDraftInput{
		Revision: targetDraft.Revision, BaseProjectRevision: targetDraft.BaseProjectRevision,
	})
	must(t, err)
	if afterRevoke.DefinitionSource.ProjectRevision <= latest.DefinitionSource.ProjectRevision {
		t.Fatalf("revocation did not release workflow removal: before=%+v after=%+v", latest.DefinitionSource, afterRevoke.DefinitionSource)
	}
}
