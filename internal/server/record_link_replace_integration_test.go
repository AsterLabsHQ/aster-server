package server_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

const replacementSelectorRelation = "issue_requirement"

const replacementInboundRelation = "one_inbound"

func createReplacementTestProject(t *testing.T, world *projectfixture.World, admin testworld.Actor, name string, limitOpposite bool) (definitionmodel.Project, int64) {
	t.Helper()
	ctx := t.Context()
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name)
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	limit := 1
	draft.Relations[0].SourceMax = &limit
	if limitOpposite {
		draft.Relations[0].TargetMax = &limit
	}
	draft.Relations = append(draft.Relations,
		configmodel.Relation{ID: replacementInboundRelation, Name: "负责缺陷", ReverseName: "负责缺陷的事项",
			SourceTypeID: "bug", TargetTypeID: "bug", SourceMax: &limit, TargetMax: &limit},
		configmodel.Relation{ID: "many", Name: "关联多条", ReverseName: "被多条关联", SourceTypeID: "bug", TargetTypeID: "bug"})
	release := publishAPITestTemplate(t, world, admin, space.ID, draft)
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	return project, config.Revision
}

func createReplacementRecord(t *testing.T, world *projectfixture.World, admin testworld.Actor, projectID, typeID, title, priority, key string) workitemmodel.Record {
	t.Helper()
	input := workitemmodel.CreateWorkItemInput{Title: title, TypeID: typeID}
	if priority != "" {
		value, err := json.Marshal(priority)
		must(t, err)
		input.Values = map[string]json.RawMessage{"priority": value}
	}
	record, err := createAPITestRecord(t, world.WorkItems, t.Context(), admin, projectID, input, key)
	must(t, err)
	return record
}

func storeReplacementTestLink(t *testing.T, world *projectfixture.World, admin testworld.Actor, projectID, relationID, sourceID, targetID string) workitemmodel.Link {
	t.Helper()
	link, err := world.WorkItems.CreateLink(t.Context(), workItemActorForAPITest(t, admin), projectID, workitemmodel.CreateLinkInput{RelationID: relationID, SourceID: sourceID, TargetID: targetID})
	must(t, err)
	return link
}

func assertReplacementLinks(t *testing.T, world *projectfixture.World, admin testworld.Actor, projectID, anchorID, direction string, want ...workitemmodel.Link) {
	t.Helper()
	page, err := world.WorkItems.ListRecordLinks(t.Context(), workItemActorForAPITest(t, admin), projectID, anchorID, workitemmodel.RecordLinkQueryInput{Direction: direction})
	must(t, err)
	got := make([]workitemmodel.Link, 0, len(page.Items))
	for _, item := range page.Items {
		got = append(got, item.Link)
	}
	if page.NextCursor != "" || !slices.Equal(got, want) {
		t.Fatalf("links after replacement = %+v, want %+v", got, want)
	}
}

func TestReplaceLinkRejectsArchivedPreviousEndpointOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	actor := workItemActorForAPITest(t, admin)
	project, revision := createReplacementTestProject(t, world, admin, "归档旧端点", true)
	for _, direction := range []string{"outbound", "inbound"} {
		t.Run(direction, func(t *testing.T) {
			ctx := t.Context()
			anchor := createReplacementRecord(t, world, admin, project.ID, "bug", "保留的端点", "", "")
			previous := createReplacementRecord(t, world, admin, project.ID, "bug", "旧端点", "", "")
			replacement := createReplacementRecord(t, world, admin, project.ID, "bug", "新端点", "", "")
			sourceID, targetID := anchor.ID, previous.ID
			if direction == "inbound" {
				sourceID, targetID = previous.ID, anchor.ID
			}
			oldLink := storeReplacementTestLink(t, world, admin, project.ID, replacementInboundRelation, sourceID, targetID)
			input := workitemmodel.ReplaceLinkInput{
				Direction: direction, AnchorID: anchor.ID, PreviousID: previous.ID,
				ReplacementID: replacement.ID, ExpectedConfigRevision: revision,
			}

			_, err := world.WorkItems.SetRecordArchived(ctx, actor, project.ID, previous.ID,
				lifecycleFixtureRevision(t, world, admin, project.ID, previous.ID), true)
			must(t, err)
			requireDomainError(t, world.WorkItems.DeleteLink(ctx, actor, project.ID, oldLink), http.StatusConflict, "record_link_archived")
			_, err = world.WorkItems.ReplaceLink(ctx, actor, project.ID, replacementInboundRelation, input, direction+"-archived")
			requireDomainError(t, err, http.StatusConflict, "record_link_archived")

			_, err = world.WorkItems.SetRecordArchived(ctx, actor, project.ID, previous.ID,
				lifecycleFixtureRevision(t, world, admin, project.ID, previous.ID), false)
			must(t, err)
			assertReplacementLinks(t, world, admin, project.ID, anchor.ID, direction, oldLink)

			newLink, err := world.WorkItems.ReplaceLink(ctx, actor, project.ID, replacementInboundRelation, input, direction+"-restored")
			must(t, err)
			if direction == "outbound" && newLink.TargetID != replacement.ID ||
				direction == "inbound" && newLink.SourceID != replacement.ID {
				t.Fatalf("replacement did not use the new endpoint: %+v", newLink)
			}
			assertReplacementLinks(t, world, admin, project.ID, anchor.ID, direction, newLink)
		})
	}
}

func TestCasLinkReplacementOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	project, revision := createReplacementTestProject(t, world, admin, "单值关联并发替换", true)
	makeRecord := func(typeID, title, priority string) workitemmodel.Record {
		t.Helper()
		return createReplacementRecord(t, world, admin, project.ID, typeID, title, priority, "")
	}
	anchor := makeRecord("bug", "待替换的缺陷", "")
	unrelated := makeRecord("bug", "独立缺陷", "")
	old := makeRecord("requirement", "原需求", "urgent")
	first := makeRecord("requirement", "并发候选一", "urgent")
	second := makeRecord("requirement", "并发候选二", "urgent")
	occupied := makeRecord("requirement", "被独立缺陷占用的需求", "urgent")
	ineligible := makeRecord("requirement", "不满足目标筛选条件", "normal")
	oldLink := storeReplacementTestLink(t, world, admin, project.ID, replacementSelectorRelation, anchor.ID, old.ID)
	unrelatedLink := storeReplacementTestLink(t, world, admin, project.ID, replacementSelectorRelation, unrelated.ID, occupied.ID)
	request := workitemmodel.ReplaceLinkInput{Direction: "outbound", AnchorID: anchor.ID, PreviousID: old.ID, ExpectedConfigRevision: revision}
	request.ReplacementID = ineligible.ID
	_, err := world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, admin), project.ID, replacementSelectorRelation, request, "wrong-category")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_link_category")
	request.ReplacementID = occupied.ID
	_, err = world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, admin), project.ID, replacementSelectorRelation, request, "occupied-target")
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	assertReplacementLinks(t, world, admin, project.ID, anchor.ID, "outbound", oldLink)
	assertReplacementLinks(t, world, admin, project.ID, unrelated.ID, "outbound", unrelatedLink)

	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	config.Modules = []configmodel.Module{{ID: "bugs", TypeID: "bug", Name: "新配置"}}
	updated, err := world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
	must(t, err)
	request.ReplacementID = first.ID
	_, err = world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, admin), project.ID, replacementSelectorRelation, request, "stale-config")
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	request.ExpectedConfigRevision = updated.Revision
	assertReplacementLinks(t, world, admin, project.ID, anchor.ID, "outbound", oldLink)

	type replacementAttempt struct {
		result workitemmodel.Link
		err    error
	}
	start := make(chan struct{})
	results := make(chan replacementAttempt, 2)
	for i, replacement := range []workitemmodel.Record{first, second} {
		input := request
		input.ReplacementID = replacement.ID
		key := fmt.Sprintf("concurrent-replacement-%d", i)
		go func() {
			<-start
			result, err := world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, admin), project.ID, replacementSelectorRelation, input, key)
			results <- replacementAttempt{result, err}
		}()
	}
	close(start)
	var winner workitemmodel.Link
	var successes, stale int
	for range 2 {
		attempt := <-results
		if attempt.err == nil {
			successes++
			winner = attempt.result
			continue
		}
		stale++
		requireDomainError(t, attempt.err, http.StatusConflict, "stale_link")
	}
	if successes != 1 || stale != 1 || winner.RelationID != replacementSelectorRelation || winner.SourceID != anchor.ID ||
		(winner.TargetID != first.ID && winner.TargetID != second.ID) {
		t.Fatalf("expected a single winning compare-and-swap, got successes=%d stale=%d edge=%+v", successes, stale, winner)
	}
	assertReplacementLinks(t, world, admin, project.ID, anchor.ID, "outbound", winner)
	assertReplacementLinks(t, world, admin, project.ID, unrelated.ID, "outbound", unrelatedLink)
	assertReplacementAudit(t, db, admin, project.ID, anchor.ID, []string{"work_item.linked", "work_item.unlinked", "work_item.linked"}, oldLink, oldLink, winner)

	// Inbound replacement counts on the target side, and the other end still has its own cap.
	target := makeRecord("bug", "被指向的缺陷", "")
	oldSource := makeRecord("bug", "原来指向的缺陷", "")
	newSource := makeRecord("bug", "新指向的缺陷", "")
	occupiedSource := makeRecord("bug", "已有另一条关联的缺陷", "")
	otherTarget := makeRecord("bug", "另一条关联的目标", "")
	inboundOld := storeReplacementTestLink(t, world, admin, project.ID, replacementInboundRelation, oldSource.ID, target.ID)
	inboundOther := storeReplacementTestLink(t, world, admin, project.ID, replacementInboundRelation, occupiedSource.ID, otherTarget.ID)
	inbound := workitemmodel.ReplaceLinkInput{Direction: "inbound", AnchorID: target.ID, PreviousID: oldSource.ID,
		ReplacementID: occupiedSource.ID, ExpectedConfigRevision: updated.Revision}
	_, err = world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, admin), project.ID, replacementInboundRelation, inbound, "occupied-source")
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	assertReplacementLinks(t, world, admin, project.ID, target.ID, "inbound", inboundOld)
	inbound.ReplacementID = newSource.ID
	inboundNew, err := world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, admin), project.ID, replacementInboundRelation, inbound, "replace-inbound")
	must(t, err)
	if inboundNew != (workitemmodel.Link{RelationID: replacementInboundRelation, SourceID: newSource.ID, TargetID: target.ID}) {
		t.Fatalf("inbound replacement reversed endpoints: %+v", inboundNew)
	}
	assertReplacementLinks(t, world, admin, project.ID, target.ID, "inbound", inboundNew)
	assertReplacementLinks(t, world, admin, project.ID, otherTarget.ID, "inbound", inboundOther)
	_, err = world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, admin), project.ID, "many", inbound, "not-single")
	requireDomainError(t, err, http.StatusBadRequest, "relation_not_single_valued")
}

func assertReplacementAudit(t *testing.T, db *sql.DB, admin testworld.Actor, projectID, sourceID string, topics []string, links ...workitemmodel.Link) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT o.event_type, a.details, o.customer_payload FROM event_outbox o
		JOIN audit_events a ON (a.tenant_id,a.project_id,a.id)=(o.tenant_id,o.project_id,o.event_id)
		WHERE (o.tenant_id,o.project_id)=($1,$2) AND o.event_type IN ('work_item.linked','work_item.unlinked')
		AND a.details #>> '{sourceId}' = $3 ORDER BY o.position`, admin.TenantID, projectID, sourceID)
	must(t, err)
	defer rows.Close()
	var i int
	for rows.Next() {
		var topic string
		var detail, rawPublicEvent []byte
		must(t, rows.Scan(&topic, &detail, &rawPublicEvent))
		var link workitemmodel.Link
		var event eventmodel.SubscriptionEvent
		must(t, json.Unmarshal(detail, &link))
		must(t, json.Unmarshal(rawPublicEvent, &event))
		if i >= len(links) || topic != topics[i] || link != links[i] || event.Type != topic || len(event.Data) != 3 {
			t.Fatalf("wrong audit/outbox pair %d: %s %+v %+v", i, topic, link, event)
		}
		i++
	}
	must(t, rows.Err())
	if i != len(links) {
		t.Fatalf("got %d relation event pairs, wanted %d", i, len(links))
	}
}

func TestApplicationLinkReplacementOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	project, revision := createReplacementTestProject(t, world, admin, "应用替换关联和授权检查", false)
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
	must(t, err)
	credential := installLinkTestApplication(t, world, admin, project, "替换单值关联应用", "viewer",
		[]string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite})
	app := issueEventTestPrincipal(t, world, credential, []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeWorkItemsWrite})
	writeOnly := issueEventTestPrincipal(t, world, credential, []string{openplatformbiz.ApplicationScopeWorkItemsWrite})
	viewer := issueEventTestPrincipal(t, world, credential, []string{openplatformbiz.ApplicationScopeWorkItemsRead})
	const key = "same-key-different-operations-and-actors"
	seed := func(creator testworld.Actor, title, createKey string) (workitemmodel.Record, workitemmodel.Record, workitemmodel.Record) {
		t.Helper()
		anchor := createReplacementRecord(t, world, creator, project.ID, "bug", title, "", createKey)
		old := createReplacementRecord(t, world, creator, project.ID, "requirement", title+"·原需求", "urgent", "")
		replacement := createReplacementRecord(t, world, creator, project.ID, "requirement", title+"·新需求", "urgent", "")
		storeReplacementTestLink(t, world, admin, project.ID, replacementSelectorRelation, anchor.ID, old.ID)
		return anchor, old, replacement
	}
	anchor, old, replacement := seed(admin, "应用替换的缺陷", "")
	otherAnchor, otherOld, otherReplacement := seed(member, "成员替换的缺陷", key)
	latest := createReplacementRecord(t, world, admin, project.ID, "requirement", "后来替换成的需求", "urgent", "")
	input := workitemmodel.ReplaceLinkInput{Direction: "outbound", AnchorID: anchor.ID, PreviousID: old.ID, ReplacementID: replacement.ID, ExpectedConfigRevision: revision}
	command := func(actor testworld.Actor, input workitemmodel.ReplaceLinkInput, key string) (workitemmodel.Link, error) {
		return world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, actor), project.ID, replacementSelectorRelation, input, key)
	}
	_, err = command(app, input, key)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)
	_, err = command(viewer, input, key)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = command(writeOnly, input, key)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	createdByApp := createReplacementRecord(t, world, app, project.ID, "bug", "应用用相同键创建其他工作项", "", key)
	setSelectorRestricted := func(restricted bool) {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=CASE WHEN $3::boolean THEN ARRAY['developer'] ELSE '{}'::text[] END
			WHERE (tenant_id,project_id,type_id,id)=($1,$2,'requirement','priority')`, admin.TenantID, project.ID, restricted)
		must(t, err)
	}
	// A current published configuration rejects protected selectors. Simulate an inconsistent stored policy.
	setSelectorRestricted(true)
	_, err = command(app, input, key)
	requireDomainError(t, err, http.StatusForbidden, "record_field_read_forbidden")
	setSelectorRestricted(false)
	oldLink := workitemmodel.Link{RelationID: replacementSelectorRelation, SourceID: anchor.ID, TargetID: old.ID}
	assertReplacementLinks(t, world, admin, project.ID, anchor.ID, "outbound", oldLink)
	appResult, err := command(app, input, key)
	must(t, err)
	_, err = command(writeOnly, input, key)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	if appResult != (workitemmodel.Link{RelationID: replacementSelectorRelation, SourceID: anchor.ID, TargetID: replacement.ID}) || createdByApp.ID == "" {
		t.Fatalf("create and replace collided in the application's receipt scope: %+v %+v", appResult, createdByApp)
	}
	memberInput := input
	memberInput.AnchorID, memberInput.PreviousID, memberInput.ReplacementID = otherAnchor.ID, otherOld.ID, otherReplacement.ID
	memberResult, err := command(member, memberInput, key)
	must(t, err)
	if memberResult != (workitemmodel.Link{RelationID: replacementSelectorRelation, SourceID: otherAnchor.ID, TargetID: otherReplacement.ID}) {
		t.Fatalf("application and member shared the same receipt: %+v", memberResult)
	}
	changed := input
	changed.ReplacementID = latest.ID
	_, err = command(app, changed, key)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	_, err = command(app, input, "")
	requireDomainError(t, err, http.StatusConflict, "stale_link")
	changed.PreviousID = replacement.ID
	newLink, err := command(app, changed, "change-after-receipt")
	must(t, err)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, old.ID, lifecycleFixtureRevision(t, world, admin, project.ID, old.ID), true)
	must(t, err)
	config, err := world.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	config.Modules = []configmodel.Module{{ID: "bugs", TypeID: "bug", Name: "已有回执不受无关配置影响"}}
	_, err = world.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
	must(t, err)
	got, err := command(app, input, key)
	must(t, err)
	if got != appResult {
		t.Fatalf("replay returned current state instead of the originally committed edge: got %+v, want %+v", got, appResult)
	}
	assertReplacementLinks(t, world, admin, project.ID, anchor.ID, "outbound", newLink)
	assertReplacementAudit(t, db, admin, project.ID, anchor.ID,
		[]string{"work_item.linked", "work_item.unlinked", "work_item.linked", "work_item.unlinked", "work_item.linked"},
		oldLink, oldLink, appResult, appResult, newLink)
	var namedAppAudits int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE (tenant_id,project_id) = ($1,$2)
		AND resource_type='record_link' AND details #>> '{sourceId}'=$3
		AND actor_member_id IS NULL AND actor_application_id=$4 AND actor_installation_id=$5`,
		admin.TenantID, project.ID, anchor.ID, credential.Installation.ApplicationID, credential.Installation.ID).Scan(&namedAppAudits))
	if namedAppAudits != 4 {
		t.Fatalf("expected application identity on both halves of two replacements, got %d audit events", namedAppAudits)
	}

	setSelectorRestricted(true)
	_, err = command(app, input, key)
	requireDomainError(t, err, http.StatusForbidden, "record_field_read_forbidden")
	_, err = command(app, changed, key)
	requireDomainError(t, err, http.StatusForbidden, "record_field_read_forbidden")
	setSelectorRestricted(false)
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, replacement.ID, lifecycleFixtureRevision(t, world, admin, project.ID, replacement.ID), true)
	must(t, err)
	_, err = command(app, input, key)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, replacement.ID, lifecycleFixtureRevision(t, world, admin, project.ID, replacement.ID), false)
	must(t, err)
	must(t, world.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = command(app, input, key)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "editor", AutomationAssign: false})
	must(t, err)

	definitionDraft, err := world.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	draft := definitionDraft.Configuration
	for i := range draft.Types {
		if draft.Types[i].ID == "requirement" {
			draft.Types[i].Visibility = "participants"
		}
	}
	release := publishAPITestTemplate(t, world, admin, project.SpaceID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, world, admin, project.ID, release)
	must(t, err)
	_, err = command(app, input, key)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	assertReplacementLinks(t, world, admin, project.ID, anchor.ID, "outbound", newLink)
}

func TestLinkReplacementRollbackOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "integration"}
	project, revision := createReplacementTestProject(t, world, admin, "关联替换事务回滚", true)
	anchor := createReplacementRecord(t, world, admin, project.ID, "bug", "原边应保存", "", "")
	old := createReplacementRecord(t, world, admin, project.ID, "requirement", "保留的需求", "urgent", "")
	replacement := createReplacementRecord(t, world, admin, project.ID, "requirement", "重试后的需求", "urgent", "")
	oldLink := storeReplacementTestLink(t, world, admin, project.ID, replacementSelectorRelation, anchor.ID, old.ID)
	input := workitemmodel.ReplaceLinkInput{Direction: "outbound", AnchorID: anchor.ID, PreviousID: old.ID,
		ReplacementID: replacement.ID, ExpectedConfigRevision: revision}
	const key = "retry-after-outbox-failure"
	// Reject only the linked half's outbox insertion after the unlink and new audit are written.
	_, err := db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT s19_reject_replacement_link
		CHECK (event_type <> 'work_item.linked') NOT VALID`)
	must(t, err)
	_, replaceErr := world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, admin), project.ID, replacementSelectorRelation, input, key)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT s19_reject_replacement_link`)
	must(t, err)
	var pgError *pgconn.PgError
	if !errors.As(replaceErr, &pgError) || pgError.Code != "23514" || pgError.ConstraintName != "s19_reject_replacement_link" {
		t.Fatalf("replacement should fail on the final linked outbox insert, got %v", replaceErr)
	}
	assertReplacementLinks(t, world, admin, project.ID, anchor.ID, "outbound", oldLink)
	assertReplacementAudit(t, db, admin, project.ID, anchor.ID, []string{"work_item.linked"}, oldLink)
	var audits, receipts int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id)=($1,$2) AND resource_type='record_link'),
		(SELECT count(*) FROM idempotency_keys WHERE (tenant_id,project_id,key)=($1,$2,$3))`,
		admin.TenantID, project.ID, key).Scan(&audits, &receipts))
	if audits != 1 || receipts != 0 {
		t.Fatalf("failed replacement leaked audit or receipt: %d events, %d receipts", audits, receipts)
	}
	newLink, err := world.WorkItems.ReplaceLink(ctx, workItemActorForAPITest(t, admin), project.ID, replacementSelectorRelation, input, key)
	must(t, err)
	if newLink != (workitemmodel.Link{RelationID: replacementSelectorRelation, SourceID: anchor.ID, TargetID: replacement.ID}) {
		t.Fatalf("retry after transaction rollback returned unexpected edge: %+v", newLink)
	}
	assertReplacementLinks(t, world, admin, project.ID, anchor.ID, "outbound", newLink)
	assertReplacementAudit(t, db, admin, project.ID, anchor.ID,
		[]string{"work_item.linked", "work_item.unlinked", "work_item.linked"}, oldLink, oldLink, newLink)
}
