package crossspace_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceRecordLinksOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	source := createLinkTestProject(t, world, admin, "跨空间来源")
	target := createLinkTestProject(t, world, admin, "跨空间目标")
	copyTemplate, err := world.Definition.CreateTemplate(ctx, definitionActor(admin), configmodel.CreateTemplateInput{
		Name: "独立同名类型", SpaceID: target.SpaceID, DraftOnly: true,
	})
	must(t, err)
	definitions := projectfixture.SampleDefinition()
	draft, err := world.Definition.SaveTemplateDraft(ctx, definitionActor(admin), copyTemplate.ID, configmodel.SaveProjectTemplateDraftInput{
		Name: copyTemplate.Name, DraftRevision: 1, Definition: &definitions,
	})
	must(t, err)
	released, err := world.Definition.PublishTemplateDraft(ctx, definitionActor(admin), copyTemplate.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	copyProject, err := world.Definition.CreateProject(ctx, definitionActor(admin), configmodel.CreateProjectInput{
		Name: "同时存在的独立模板项目", SpaceID: target.SpaceID, TemplateID: copyTemplate.ID, TemplateRevision: released.Revision,
	})
	must(t, err)
	create := func(project, title, workflow string) workitemmodel.Record {
		t.Helper()
		record, err := world.WorkItems.CreateWorkItem(ctx, workItemActor(admin), project, workitemmodel.CreateWorkItemInput{Title: title, TypeID: "bug", WorkflowID: workflow}, "")
		must(t, err)
		return record
	}
	anchor := create(source.ID, "来源记录", "regular")
	peer := create(target.ID, "可关联目标", "regular")
	alternative := create(target.ID, "另一可关联目标", "regular")
	outOfFlow := create(target.ID, "不可用流程", "hotfix")
	outOfFamily := create(copyProject.ID, "不同定义族", "regular")
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(admin), source.ID, editor.MemberID, "editor")
	must(t, err)
	one := 1
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(admin), source.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "下游交付", ReverseName: "上游需求", SourceMax: &one,
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.SpaceID, ProjectID: source.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.SpaceID, ProjectID: target.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
	})
	must(t, err)
	createLink := func(actor testworld.Actor, record workitemmodel.Record, project definitionmodel.Project) (crossspacemodel.CrossSpaceRecordLink, error) {
		return crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(actor), source.ID, anchor.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: relation.ID, TargetProjectID: project.ID, TargetRecordID: record.ID,
		})
	}
	_, err = createLink(admin, peer, target)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = createLink(admin, outOfFlow, target)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_link_endpoint")
	_, err = createLink(admin, outOfFamily, copyProject)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_link_endpoint")
	_, err = createLink(testworld.Actor{TenantID: "foreign", MemberID: admin.MemberID}, peer, target)
	requireStatus(t, err, http.StatusNotFound)

	query := crossspacemodel.CrossSpaceCandidateQueryInput{RelationID: relation.ID, Limit: 1}
	candidates, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(admin), source.ID, anchor.ID, query)
	must(t, err)
	if len(candidates.Items) != 1 || candidates.NextCursor == "" {
		t.Fatalf("expected paginated candidates, got %+v", candidates)
	}
	query.Cursor = candidates.NextCursor
	next, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(admin), source.ID, anchor.ID, query)
	must(t, err)
	if len(next.Items) != 1 || next.Items[0].ID == candidates.Items[0].ID || next.NextCursor != "" {
		t.Fatalf("unexpected next candidates %+v", next)
	}
	first, second := candidates.Items[0], next.Items[0]
	if (first.ID != peer.ID && first.ID != alternative.ID) || (second.ID != peer.ID && second.ID != alternative.ID) {
		t.Fatalf("workflow or template family escaped the candidates query %+v %+v", first, second)
	}
	query.Cursor = ""
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(editor), source.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")

	type attempt struct {
		link crossspacemodel.CrossSpaceRecordLink
		err  error
	}
	attempts := make(chan attempt, 2)
	for _, record := range []workitemmodel.Record{peer, alternative} {
		go func() {
			link, err := createLink(admin, record, target)
			attempts <- attempt{link: link, err: err}
		}()
	}
	var linked crossspacemodel.CrossSpaceRecordLink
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
	reverse, err := crossSpace.CreateCrossSpaceRecordLink(ctx, crossSpaceActor(admin), target.ID, linked.TargetRecordID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
		RelationID: relation.ID, TargetProjectID: source.ID, TargetRecordID: anchor.ID,
	})
	must(t, err)
	if reverse.ID != linked.ID || reverse.Direction != "inbound" || reverse.Record.ID != anchor.ID {
		t.Fatalf("reverse retry did not reuse link: %+v", reverse)
	}
	inbound, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(admin), target.ID, linked.TargetRecordID, crossspacemodel.CrossSpaceLinkQueryInput{})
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
			page, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(admin), direction.projectID, direction.recordID, crossspacemodel.CrossSpaceLinkQueryInput{})
			must(t, err)
			if len(page.Items) != 1 || page.Items[0].ID != linked.ID || page.Items[0].Direction != direction.name ||
				page.Items[0].Record.ProjectID != direction.oppositeProjectID || page.Items[0].Record.ID != direction.oppositeRecordID {
				t.Fatalf("unexpected %s endpoint projection: %+v", direction.name, page)
			}
		}
	})
	unseen, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(editor), source.ID, anchor.ID, crossspacemodel.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(unseen.Items) != 0 || len(unseen.Relations) != 0 {
		t.Fatalf("related project escaped grants %+v", unseen)
	}
	err = crossSpace.DeleteCrossSpaceRecordLink(ctx, crossSpaceActor(editor), source.ID, anchor.ID, linked.ID)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")

	credential := installLinkTestApplication(t, world, admin, source, "跨空间关系应用", "editor",
		[]string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite, openplatformbiz.ApplicationScopeEventsRead})
	app := issueEventTestPrincipal(t, world, credential, nil)
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, crossSpaceActor(app), source.ID, anchor.ID, query)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, actorSubject(admin), admin.RequestID, credential.Installation.ID, target.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	appPage, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(app), source.ID, anchor.ID, crossspacemodel.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(appPage.Items) != 1 || appPage.Items[0].ID != linked.ID {
		t.Fatalf("both grants should authorize a public record link %+v", appPage)
	}
	must(t, crossSpace.DeleteCrossSpaceRecordLink(ctx, crossSpaceActor(app), target.ID, linked.TargetRecordID, linked.ID))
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
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(admin), target.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	finalPage, err := crossSpace.ListCrossSpaceRecordLinks(ctx, crossSpaceActor(app), source.ID, anchor.ID, crossspacemodel.CrossSpaceLinkQueryInput{})
	must(t, err)
	if len(finalPage.Items) != 0 || len(finalPage.Relations) != 0 {
		t.Fatalf("revoked relation remained visible %+v", finalPage)
	}
	_, err = createLink(app, peer, target)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_link_not_found")

}
