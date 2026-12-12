package crossspace_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/openplatform"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/schema"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/pgfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

func TestCrossSpaceFieldCandidateScopesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	newProject := func(name string) definitioncontract.Project {
		t.Helper()
		space, err := world.Definition.CreateSpace(ctx, definitionActor(admin), name+"空间")
		must(t, err)
		draft := projectfixture.SampleDefinition()
		draft.Types[0].CrossSpaceFields = []crossspacecontract.ProjectCrossSpaceFieldDefinition{{
			ID: "delivery", Name: "交付", Contexts: []string{"create", "detail"},
		}}
		project, err := createConfiguredProject(ctx, world.Definition, admin, configmodel.CreateProjectInput{
			Name: name, SpaceID: space.ID}, draft)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project
	}
	source, target := newProject("产品研发"), newProject("版本交付")
	_, err := world.Definition.ReplaceSpaceBusinessLines(ctx, definitionActor(admin), source.SpaceID, definition.ReplaceBusinessLineDirectoryInput{
		Items: []definitioncontract.BusinessLineDefinition{{ID: "ios", Name: "iOS", Active: true}},
	})
	must(t, err)
	_, err = world.Definition.ReplaceSpaceBusinessLines(ctx, definitionActor(admin), target.SpaceID, definition.ReplaceBusinessLineDirectoryInput{
		Items: []definitioncontract.BusinessLineDefinition{{ID: "other", Name: "对端业务线", Active: true}},
	})
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), source.SpaceID, crossspacecontract.CreateCrossSpaceRelationInput{
		Name: "交付版本", ReverseName: "交付需求",
		Source: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug"},
		Target: crossspacecontract.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	bind := func(project definitioncontract.Project, policy *crossspacecontract.CrossSpaceCandidateScope) crossspacecontract.ProjectCrossSpaceFieldBindings {
		t.Helper()
		bindings, err := crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, crossSpaceActor(admin), project.ID, crossspacecontract.ReplaceProjectCrossSpaceFieldBindingsInput{
			Bindings: []crossspacecontract.ProjectCrossSpaceFieldBinding{{TypeID: "bug", FieldID: "delivery", RelationID: relation.ID, CandidateScope: policy}},
		})
		must(t, err)
		return bindings
	}
	bindings := bind(source, &crossspacecontract.CrossSpaceCandidateScope{
		ExcludeStatuses: []string{"closed"}, TitleContains: "Release",
		ByBusinessLine: []crossspacecontract.CrossSpaceCandidateBusinessLineRule{{BusinessLineID: "ios", TitleContains: "ios"}},
	})
	bind(target, &crossspacecontract.CrossSpaceCandidateScope{TitleContains: "ready", ExcludeStatuses: []string{"closed"}})
	install := installLinkTestApplication(t, world, admin, source, "交付范围应用", "editor",
		[]string{openplatform.ApplicationScopeWorkItemsRead, openplatform.ApplicationScopeWorkItemsWrite})
	_, err = world.OpenPlatform.SetApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, install.Installation.ID, target.ID, "editor")
	must(t, err)
	app := issueEventTestPrincipal(t, world, install, nil)

	newRecord := func(project definitioncontract.Project, title, line string) workitemcontract.Record {
		t.Helper()
		record, err := world.WorkItems.CreateRecord(ctx, workItemActor(admin), project.ID, workitemcontract.CreateWorkItemInput{TypeID: "bug", Title: title, BusinessLineID: line}, "")
		must(t, err)
		return record
	}
	closeRecord := func(project definitioncontract.Project, record workitemcontract.Record) workitemcontract.Record {
		t.Helper()
		status := "closed"
		updated, err := world.WorkItems.UpdateRecord(ctx, workItemActor(admin), project.ID, record.ID, workitemcontract.UpdateRecordTxInput{Revision: record.Revision, Status: &status})
		must(t, err)
		return updated
	}
	closed := closeRecord(target, newRecord(target, "iOS Release closed", ""))
	wrongTitle := newRecord(target, "iOS build", "")
	android := newRecord(target, "Android Release", "")
	ios := newRecord(target, "iOS RELEASE", "")
	anchor := newRecord(source, "Ready to ship", "ios")
	notReady := newRecord(source, "Draft", "ios")

	assertCandidates := func(page crossspacecontract.CrossSpaceCandidatePage, want ...string) {
		t.Helper()
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		slices.Sort(want)
		if !slices.Equal(ids, want) || page.Items == nil || page.NextCursor != "" {
			t.Fatalf("candidate page %+v, want ids %+v", page, want)
		}
	}
	formCandidates := func(actor testworld.Actor, line, title string, limit int) crossspacecontract.CrossSpaceCandidatePage {
		t.Helper()
		page, err := crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(actor), source.ID, "bug", "delivery", crossspacecontract.CrossSpaceFieldCandidateQueryInput{
			BusinessLineID: line, SourceTitle: title, Limit: limit,
		})
		must(t, err)
		return page
	}
	link := func(actor testworld.Actor, from definitioncontract.Project, anchor workitemcontract.Record, to definitioncontract.Project, peer workitemcontract.Record,
		field *crossspacecontract.CrossSpaceFieldLinkGuard) (crossspacecontract.CrossSpaceRecordLink, error) {
		t.Helper()
		return crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(actor), from.ID, anchor.ID, crossspacecontract.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: to.ID, TargetRecordID: peer.ID, Field: field,
		})
	}
	detail, err := world.WorkItems.RecordDetailForm(ctx, workItemActor(editor), source.ID, anchor.ID)
	must(t, err)
	guard := crossspacecontract.CrossSpaceFieldLinkGuard{
		FieldID: "delivery", ExpectedConfigRevision: detail.ConfigRevision, ExpectedCrossSpaceFieldBindingsRevision: bindings.Revision,
	}
	for _, actor := range []testworld.Actor{editor, app} {
		assertCandidates(formCandidates(actor, "ios", "Ready to ship", 1), ios.ID)
		assertCandidates(formCandidates(actor, "", "Ready to ship", 0), ios.ID, android.ID)
		assertCandidates(formCandidates(actor, "ios", "Draft", 0))
		_, err = crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(actor), source.ID, "bug", "delivery", crossspacecontract.CrossSpaceFieldCandidateQueryInput{
			BusinessLineID: "other", SourceTitle: "Ready to ship",
		})
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		fromSource, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(actor), source.ID, anchor.ID, crossspacecontract.CrossSpaceCandidateQueryInput{
			RelationID: relation.ID, Limit: 1,
		})
		must(t, err)
		assertCandidates(fromSource, ios.ID)
		fromTarget, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(actor), target.ID, android.ID, crossspacecontract.CrossSpaceCandidateQueryInput{RelationID: relation.ID})
		must(t, err)
		assertCandidates(fromTarget)
		for _, rejected := range []workitemcontract.Record{closed, wrongTitle, android} {
			_, err = link(actor, source, anchor, target, rejected, nil)
			requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
			_, err = link(actor, target, rejected, source, anchor, nil)
			requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		}
		_, err = link(actor, source, anchor, target, android, &guard)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		_, err = link(actor, source, notReady, target, ios, nil)
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		_, err = world.WorkItems.CreateRecord(ctx, workItemActor(actor), source.ID, workitemcontract.CreateWorkItemInput{
			TypeID: "bug", Title: "Ready rollback", BusinessLineID: "ios",
			CrossSpaceFieldValues: map[string][]crossspacecontract.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: android.ID}}},
		}, "")
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
		_, err = world.WorkItems.CreateRecord(ctx, workItemActor(actor), source.ID, workitemcontract.CreateWorkItemInput{
			TypeID: "bug", Title: "Draft rollback", BusinessLineID: "ios",
			CrossSpaceFieldValues: map[string][]crossspacecontract.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: ios.ID}}},
		}, "")
		requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	}
	var rolledBack int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id, project_id) = ($1, $2)
		AND title IN ('Ready rollback', 'Draft rollback')`, admin.TenantID, source.ID).Scan(&rolledBack))
	if rolledBack != 0 {
		t.Fatal("out-of-scope field input committed work item creation")
	}
	submitted, err := world.WorkItems.CreateRecord(ctx, workItemActor(editor), source.ID, workitemcontract.CreateWorkItemInput{
		TypeID: "bug", Title: "Ready for delivery", BusinessLineID: "ios",
		CrossSpaceFieldValues: map[string][]crossspacecontract.CrossSpaceFieldValue{"delivery": {{ProjectID: target.ID, RecordID: ios.ID}}},
	}, "")
	must(t, err)
	createdLinks, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(editor), source.ID, submitted.ID, crossspacecontract.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(createdLinks.Items) != 1 || createdLinks.Items[0].Record.ID != ios.ID {
		t.Fatalf("valid creation did not commit the edge: %+v", createdLinks)
	}

	draftPage := formCandidates(editor, "", "Ready to ship", 1)
	if len(draftPage.Items) != 1 || draftPage.NextCursor == "" {
		t.Fatalf("expected a draft candidate cursor: %+v", draftPage)
	}
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "delivery", crossspacecontract.CrossSpaceFieldCandidateQueryInput{
		BusinessLineID: "ios", SourceTitle: "Ready to ship", Cursor: draftPage.NextCursor,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = crossSpace.CrossSpaceFieldCandidates(ctx, crossSpaceActor(editor), source.ID, "bug", "delivery", crossspacecontract.CrossSpaceFieldCandidateQueryInput{
		SourceTitle: "Ready changed", Cursor: draftPage.NextCursor,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	initial, err := link(editor, source, anchor, target, ios, &guard)
	must(t, err)
	ios = closeRecord(target, ios)
	assertCandidates(formCandidates(editor, "ios", "Ready to ship", 0))
	history, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(editor), source.ID, anchor.ID, crossspacecontract.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(history.Items) != 1 || history.Items[0].ID != initial.ID {
		t.Fatalf("existing edge not visible after counterpart left scope: %+v", history)
	}
	replay, err := link(app, target, ios, source, anchor, nil)
	must(t, err)
	if replay.ID != initial.ID {
		t.Fatalf("expected original edge on replay, got %+v", replay)
	}
	must(t, crossSpace.DeleteCrossSpaceFieldRecordLink(ctx, crossSpaceActor(editor), source.ID, anchor.ID, initial.ID, guard))
	_, err = link(editor, source, anchor, target, ios, nil)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
}
