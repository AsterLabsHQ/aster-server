package store_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/store"
)

func TestCrossSpaceRecordLinksOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	source := createLinkTestProject(t, repo, admin, "跨空间来源")
	target := createLinkTestProject(t, repo, admin, "跨空间目标")
	copyTemplate, err := repo.CreateTemplate(ctx, admin, store.CreateTemplateInput{
		Name: "独立同名类型", SpaceID: target.SpaceID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	definitions := sampleSpaceConfiguration()
	draft, err := repo.SaveTemplateDraft(ctx, admin, copyTemplate.ID, store.SaveProjectTemplateDraftInput{
		Name: copyTemplate.Name, DraftRevision: 1, SpaceConfiguration: &definitions,
	})
	must(t, err)
	released, err := repo.PublishTemplateDraft(ctx, admin, copyTemplate.ID, draft.DraftRevision)
	must(t, err)
	copyProject, err := repo.CreateProject(ctx, admin, store.CreateProjectInput{
		Name: "同时存在的独立模板项目", SpaceID: target.SpaceID, TemplateID: copyTemplate.ID, TemplateRevision: released.Revision,
	})
	must(t, err)
	create := func(project, title, workflow string) store.Record {
		t.Helper()
		record, err := repo.CreateRecord(ctx, admin, project, store.CreateRecordInput{Title: title, TypeID: "bug", WorkflowID: workflow}, "")
		must(t, err)
		return record
	}
	anchor := create(source.ID, "来源记录", "regular")
	peer := create(target.ID, "可关联目标", "regular")
	alternative := create(target.ID, "另一可关联目标", "regular")
	outOfFlow := create(target.ID, "不可用流程", "hotfix")
	outOfFamily := create(copyProject.ID, "不同定义族", "regular")
	_, err = repo.SetProjectMember(ctx, admin, source.ID, editor.MemberID, "editor")
	must(t, err)
	one := 1
	relation, err := repo.CreateCrossSpaceRelation(ctx, admin, source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "下游交付", ReverseName: "上游需求", SourceMax: &one,
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	createLink := func(actor store.Principal, record store.Record, project store.Project) (store.CrossSpaceRecordLink, error) {
		return repo.CreateCrossSpaceRecordLink(ctx, actor, source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: project.ID, TargetRecordID: record.ID,
		})
	}
	_, err = createLink(admin, peer, target)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	relation, err = repo.AcceptCrossSpaceRelation(ctx, admin, target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = createLink(admin, outOfFlow, target)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_link_endpoint")
	_, err = createLink(admin, outOfFamily, copyProject)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_link_endpoint")
	_, err = createLink(store.Principal{TenantID: "foreign", MemberID: admin.MemberID}, peer, target)
	requireStatus(t, err, http.StatusNotFound)

	query := store.CrossSpaceCandidateQueryInput{RelationID: relation.ID, Limit: 1}
	candidates, err := repo.ListCrossSpaceLinkCandidates(ctx, admin, source.ID, anchor.ID, query)
	must(t, err)
	if len(candidates.Items) != 1 || candidates.NextCursor == "" {
		t.Fatalf("expected paginated candidates, got %+v", candidates)
	}
	query.Cursor = candidates.NextCursor
	next, err := repo.ListCrossSpaceLinkCandidates(ctx, admin, source.ID, anchor.ID, query)
	must(t, err)
	if len(next.Items) != 1 || next.Items[0].ID == candidates.Items[0].ID || next.NextCursor != "" {
		t.Fatalf("unexpected next candidates %+v", next)
	}
	first, second := candidates.Items[0], next.Items[0]
	if (first.ID != peer.ID && first.ID != alternative.ID) || (second.ID != peer.ID && second.ID != alternative.ID) {
		t.Fatalf("workflow or template family escaped the candidates query %+v %+v", first, second)
	}
	query.Cursor = ""
	_, err = repo.ListCrossSpaceLinkCandidates(ctx, editor, source.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")

	type attempt struct {
		link store.CrossSpaceRecordLink
		err  error
	}
	attempts := make(chan attempt, 2)
	for _, record := range []store.Record{peer, alternative} {
		go func() {
			link, err := createLink(admin, record, target)
			attempts <- attempt{link: link, err: err}
		}()
	}
	var linked store.CrossSpaceRecordLink
	for range 2 {
		result := <-attempts
		if result.err == nil {
			if linked.ID != "" {
				t.Fatalf("concurrent links exceeded cardinality: %+v %+v", linked, result.link)
			}
			linked = result.link
		} else {
			requireDomainError(t, result.err, http.StatusConflict, "relation_limit")
		}
	}
	if linked.ID == "" || linked.Direction != "outbound" || linked.SourceRecordID != anchor.ID {
		t.Fatalf("unexpected link %+v", linked)
	}
	reverse, err := repo.CreateCrossSpaceRecordLink(ctx, admin, target.ID, linked.TargetRecordID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: source.ID, TargetRecordID: anchor.ID,
	})
	must(t, err)
	if reverse.ID != linked.ID || reverse.Direction != "inbound" || reverse.Record.ID != anchor.ID {
		t.Fatalf("reverse retry did not reuse link: %+v", reverse)
	}
	inbound, err := repo.ListCrossSpaceRecordLinks(ctx, admin, target.ID, linked.TargetRecordID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(inbound.Items) != 1 || inbound.Items[0].ID != linked.ID || inbound.Items[0].Direction != "inbound" || len(inbound.Relations) != 1 {
		t.Fatalf("unexpected inbound links %+v", inbound)
	}
	t.Run("scoped native endpoints", func(t *testing.T) {
		readNative := func() (string, string) {
			t.Helper()
			var sourceID, targetID string
			must(t, db.QueryRowContext(ctx, `SELECT source_record_id, target_record_id
				FROM cross_space_record_links WHERE (tenant_id, id, source_project_id, target_project_id) = ($1, $2, $3, $4)`,
				admin.TenantID, linked.ID, source.ID, target.ID).Scan(&sourceID, &targetID))
			return sourceID, targetID
		}
		if sourceID, targetID := readNative(); sourceID != anchor.ID || targetID != linked.TargetRecordID {
			t.Fatalf("cross-space link did not preserve its scoped native IDs: %q / %q", sourceID, targetID)
		}
		_, err := db.ExecContext(ctx, `UPDATE cross_space_record_links SET target_record_id = $3
			WHERE (tenant_id, id) = ($1, $2)`, admin.TenantID, linked.ID, anchor.ID)
		var fk *pgconn.PgError
		if !errors.As(err, &fk) || fk.Code != "23503" || fk.ConstraintName != "cross_space_record_links_tenant_id_target_project_id_targe_fkey" {
			t.Fatalf("expected scoped target UUID foreign key to reject an ID from the source project: %v", err)
		}
		for _, direction := range []struct {
			name, projectID, recordID, oppositeProjectID, oppositeRecordID string
		}{
			{"outbound", source.ID, anchor.ID, target.ID, linked.TargetRecordID},
			{"inbound", target.ID, linked.TargetRecordID, source.ID, anchor.ID},
		} {
			page, err := repo.ListCrossSpaceRecordLinks(ctx, admin, direction.projectID, direction.recordID, store.CrossSpaceLinkQueryInput{})
			must(t, err)
			if len(page.Items) != 1 || page.Items[0].ID != linked.ID || page.Items[0].Direction != direction.name ||
				page.Items[0].Record.ProjectID != direction.oppositeProjectID || page.Items[0].Record.ID != direction.oppositeRecordID {
				t.Fatalf("unexpected %s endpoint projection: %+v", direction.name, page)
			}
		}
	})
	unseen, err := repo.ListCrossSpaceRecordLinks(ctx, editor, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(unseen.Items) != 0 || len(unseen.Relations) != 0 {
		t.Fatalf("related project escaped grants %+v", unseen)
	}
	err = repo.DeleteCrossSpaceRecordLink(ctx, editor, source.ID, anchor.ID, linked.ID)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")

	credential := installLinkTestApplication(t, repo, admin, source, "跨空间关系应用", "editor",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite, store.ApplicationScopeEventsRead})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	_, err = repo.ListCrossSpaceLinkCandidates(ctx, app, source.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = repo.SetApplicationProjectGrant(ctx, admin, credential.Installation.ID, target.ID, "editor")
	must(t, err)
	appPage, err := repo.ListCrossSpaceRecordLinks(ctx, app, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(appPage.Items) != 1 || appPage.Items[0].ID != linked.ID {
		t.Fatalf("both grants should authorize a public record link %+v", appPage)
	}
	must(t, repo.DeleteCrossSpaceRecordLink(ctx, app, target.ID, linked.TargetRecordID, linked.ID))
	linked, err = createLink(app, peer, target)
	must(t, err)
	// The initial link had no eligible consumers. Retrying recipient capture
	// after an application receives both grants must keep that audience empty.
	_, err = db.ExecContext(ctx, `SELECT capture_cross_space_event_authorizations(tenant_id, event_id, $3, $4)
		FROM event_outbox WHERE tenant_id = $1 AND event_type = 'work_item.cross_space_linked'
		AND payload #>> '{resource,id}' = $2`, admin.TenantID, reverse.ID, source.ID, target.ID)
	must(t, err)
	var total, exported, sealed, recipients, audits int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(customer_payload),
		count(*) FILTER (WHERE cross_space_authorizations_captured)
		FROM event_outbox WHERE event_type IN ('work_item.cross_space_linked','work_item.cross_space_unlinked')`).
		Scan(&total, &exported, &sealed))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM cross_space_event_authorizations
		WHERE installation_id = $1`, credential.Installation.ID).Scan(&recipients))
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE resource_type = 'cross_space_link'`).Scan(&audits))
	if total != 6 || exported != total || sealed != total || recipients != 4 || audits != total {
		t.Fatalf("unexpected cross-space outbox counts: total=%d public=%d sealed=%d recipients=%d audits=%d",
			total, exported, sealed, recipients, audits)
	}
	_, err = repo.RevokeCrossSpaceRelation(ctx, admin, target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	finalPage, err := repo.ListCrossSpaceRecordLinks(ctx, app, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(finalPage.Items) != 0 || len(finalPage.Relations) != 0 {
		t.Fatalf("revoked relation remained visible %+v", finalPage)
	}
	_, err = createLink(app, peer, target)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")

	independent, err := repo.CreateCrossSpaceRelation(ctx, admin, source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "独立模板关联", ReverseName: "常规空间需求",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, TemplateID: copyTemplate.ID, TypeID: "bug"},
	})
	must(t, err)
	independent, err = repo.AcceptCrossSpaceRelation(ctx, admin, target.SpaceID, independent.ID, independent.Revision)
	must(t, err)
	independentPage, err := repo.ListCrossSpaceLinkCandidates(ctx, admin, source.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{
		RelationID: independent.ID,
	})
	must(t, err)
	if len(independentPage.Items) != 1 || independentPage.Items[0].ID != outOfFamily.ID {
		t.Fatalf("independent template link did not resolve its own definition family: %+v", independentPage)
	}
	_, err = repo.CreateCrossSpaceRecordLink(ctx, admin, source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: independent.ID, TargetProjectID: copyProject.ID, TargetRecordID: outOfFamily.ID,
	})
	must(t, err)
	nativeVersions, err := repo.SpaceReleases(ctx, admin, target.SpaceID)
	must(t, err)
	adopted, err := repo.AdoptProjectSpaceRelease(ctx, admin, copyProject.ID, 1, nativeVersions[0].Revision)
	must(t, err)
	stillPinned, err := repo.ListCrossSpaceRecordLinks(ctx, admin, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(stillPinned.Items) != 1 || stillPinned.Items[0].RelationID != independent.ID || len(stillPinned.Relations) != 1 {
		t.Fatalf("adopting the native definition changed an unmigrated record's family: %+v", stillPinned)
	}
	migration := store.RecordWorkflowMigrationInput{ExpectedConfigRevision: adopted.Revision, Records: []store.RecordWorkflowMigrationRecordInput{{
		RecordID: outOfFamily.ID, ExpectedRevision: outOfFamily.Revision, TargetWorkflowID: "regular", TargetStatusID: "open",
	}}}
	preview, err := repo.PreviewRecordWorkflowMigration(ctx, admin, copyProject.ID, migration)
	must(t, err)
	if !preview.CanApply {
		t.Fatalf("expected a valid same-ID workflow migration to the native family: %+v", preview)
	}
	_, err = repo.ApplyRecordWorkflowMigration(ctx, admin, copyProject.ID, migration, preview.PreviewHash)
	must(t, err)
	for _, endpoint := range [][2]string{{source.ID, anchor.ID}, {copyProject.ID, outOfFamily.ID}} {
		page, err := repo.ListCrossSpaceRecordLinks(ctx, admin, endpoint[0], endpoint[1], store.CrossSpaceLinkQueryInput{})
		must(t, err)
		if len(page.Items) != 0 || len(page.Relations) != 0 {
			t.Fatalf("a migrated record remained eligible for its old family: %+v", page)
		}
	}
	_, err = repo.ListCrossSpaceLinkCandidates(ctx, admin, source.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{RelationID: independent.ID})
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = repo.CreateCrossSpaceRecordLink(ctx, admin, source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: independent.ID, TargetProjectID: copyProject.ID, TargetRecordID: outOfFamily.ID,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_link_endpoint")
	native, err := repo.CreateCrossSpaceRelation(ctx, admin, source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "空间来源关联", ReverseName: "常规空间需求",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	native, err = repo.AcceptCrossSpaceRelation(ctx, admin, target.SpaceID, native.ID, native.Revision)
	must(t, err)
	nativeCandidates, err := repo.ListCrossSpaceLinkCandidates(ctx, admin, source.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{
		RelationID: native.ID, Search: "不同定义族",
	})
	must(t, err)
	if len(nativeCandidates.Items) != 1 || nativeCandidates.Items[0].ID != outOfFamily.ID {
		t.Fatalf("workflow migration did not enable selection from the new family: %+v", nativeCandidates)
	}
	nativeLink, err := repo.CreateCrossSpaceRecordLink(ctx, admin, source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: native.ID, TargetProjectID: copyProject.ID, TargetRecordID: outOfFamily.ID,
	})
	must(t, err)
	must(t, repo.DeleteCrossSpaceRecordLink(ctx, admin, copyProject.ID, outOfFamily.ID, nativeLink.ID))

	_, err = repo.SetProjectMember(ctx, admin, target.ID, editor.MemberID, "editor")
	must(t, err)
	privateRecord, err := repo.CreateRecord(ctx, admin, target.ID, store.CreateRecordInput{Title: "保密下游记录", TypeID: "private-case"}, "")
	must(t, err)
	private, err := repo.CreateCrossSpaceRelation(ctx, admin, source.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "受限下游关联", ReverseName: "普通上游需求",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, TypeID: "bug"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, TypeID: "private-case"},
	})
	must(t, err)
	private, err = repo.AcceptCrossSpaceRelation(ctx, admin, target.SpaceID, private.ID, private.Revision)
	must(t, err)
	privateLink, err := repo.CreateCrossSpaceRecordLink(ctx, admin, source.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
		RelationID: private.ID, TargetProjectID: target.ID, TargetRecordID: privateRecord.ID,
	})
	must(t, err)
	privateCandidates, err := repo.ListCrossSpaceLinkCandidates(ctx, editor, source.ID, anchor.ID, store.CrossSpaceCandidateQueryInput{
		RelationID: private.ID,
	})
	must(t, err)
	if len(privateCandidates.Items) != 0 {
		t.Fatalf("private record was returned to a non-participant: %+v", privateCandidates)
	}
	memberLinks, err := repo.ListCrossSpaceRecordLinks(ctx, editor, source.ID, anchor.ID, store.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(memberLinks.Items) != 0 {
		t.Fatalf("private relation endpoint escaped row authorization: %+v", memberLinks)
	}
	err = repo.DeleteCrossSpaceRecordLink(ctx, editor, source.ID, anchor.ID, privateLink.ID)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
}
