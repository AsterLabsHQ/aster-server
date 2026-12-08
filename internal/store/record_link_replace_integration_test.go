package store_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

const replacementSelectorRelation = "issue_requirement"
const replacementInboundRelation = "one_inbound"

func createReplacementTestProject(t *testing.T, repo *store.Store, admin store.Principal, name string, limitOpposite bool) (store.Project, int64) {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name)
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	limit := 1
	draft.Relations[0].SourceMax = &limit
	if limitOpposite {
		draft.Relations[0].TargetMax = &limit
	}
	draft.Relations = append(draft.Relations,
		store.Relation{ID: replacementInboundRelation, Name: "负责缺陷", ReverseName: "负责缺陷的事项",
			SourceTypeID: "bug", TargetTypeID: "bug", SourceMax: &limit, TargetMax: &limit},
		store.Relation{ID: "many", Name: "关联多条", ReverseName: "被多条关联", SourceTypeID: "bug", TargetTypeID: "bug"})
	release := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	return project, config.Revision
}

func createReplacementRecord(t *testing.T, repo *store.Store, admin store.Principal, projectID, typeID, title, priority, key string) store.Record {
	t.Helper()
	input := store.CreateRecordInput{Title: title, TypeID: typeID}
	if priority != "" {
		value, err := json.Marshal(priority)
		must(t, err)
		input.Values = map[string]json.RawMessage{"priority": value}
	}
	record, err := createRecordForTest(repo, t.Context(), admin, projectID, input, key)
	must(t, err)
	return record
}

func storeReplacementTestLink(t *testing.T, repo *store.Store, admin store.Principal, projectID, relationID, sourceID, targetID string) store.Link {
	t.Helper()
	link, err := workItemServiceForTest(repo).CreateLink(t.Context(), workItemActorForTest(admin), projectID, store.CreateLinkInput{RelationID: relationID, SourceID: sourceID, TargetID: targetID})
	must(t, err)
	return link
}

func assertReplacementLinks(t *testing.T, repo *store.Store, admin store.Principal, projectID, anchorID, direction string, want ...store.Link) {
	t.Helper()
	page, err := workItemServiceForTest(repo).ListRecordLinks(t.Context(), workItemActorForTest(admin), projectID, anchorID, workitemfixture.RecordLinkQueryInput{Direction: direction})
	must(t, err)
	got := make([]store.Link, 0, len(page.Items))
	for _, item := range page.Items {
		got = append(got, item.Link)
	}
	if page.NextCursor != "" || !slices.Equal(got, want) {
		t.Fatalf("links after replacement = %+v, want %+v", got, want)
	}
}

func exerciseCasLinkReplacement(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, revision := createReplacementTestProject(t, repo, admin, "单值关联并发替换", true)
	makeRecord := func(typeID, title, priority string) store.Record {
		t.Helper()
		return createReplacementRecord(t, repo, admin, project.ID, typeID, title, priority, "")
	}
	anchor := makeRecord("bug", "待替换的缺陷", "")
	unrelated := makeRecord("bug", "独立缺陷", "")
	old := makeRecord("requirement", "原需求", "urgent")
	first := makeRecord("requirement", "并发候选一", "urgent")
	second := makeRecord("requirement", "并发候选二", "urgent")
	occupied := makeRecord("requirement", "被独立缺陷占用的需求", "urgent")
	ineligible := makeRecord("requirement", "不满足目标筛选条件", "normal")
	oldLink := storeReplacementTestLink(t, repo, admin, project.ID, replacementSelectorRelation, anchor.ID, old.ID)
	unrelatedLink := storeReplacementTestLink(t, repo, admin, project.ID, replacementSelectorRelation, unrelated.ID, occupied.ID)
	request := workitemfixture.ReplaceLinkInput{Direction: "outbound", AnchorID: anchor.ID, PreviousID: old.ID, ExpectedConfigRevision: revision}
	request.ReplacementID = ineligible.ID
	_, err := workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(admin), project.ID, replacementSelectorRelation, request, "wrong-category")
	requireDomainError(t, err, http.StatusBadRequest, "invalid_link_category")
	request.ReplacementID = occupied.ID
	_, err = workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(admin), project.ID, replacementSelectorRelation, request, "occupied-target")
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	assertReplacementLinks(t, repo, admin, project.ID, anchor.ID, "outbound", oldLink)
	assertReplacementLinks(t, repo, admin, project.ID, unrelated.ID, "outbound", unrelatedLink)

	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.Modules = []store.Module{{ID: "bugs", TypeID: "bug", Name: "新配置"}}
	updated, err := definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	request.ReplacementID = first.ID
	_, err = workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(admin), project.ID, replacementSelectorRelation, request, "stale-config")
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	request.ExpectedConfigRevision = updated.Revision
	assertReplacementLinks(t, repo, admin, project.ID, anchor.ID, "outbound", oldLink)

	type replacementAttempt struct {
		result store.Link
		err    error
	}
	start := make(chan struct{})
	results := make(chan replacementAttempt, 2)
	for i, replacement := range []store.Record{first, second} {
		input := request
		input.ReplacementID = replacement.ID
		key := fmt.Sprintf("concurrent-replacement-%d", i)
		go func() {
			<-start
			result, err := workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(admin), project.ID, replacementSelectorRelation, input, key)
			results <- replacementAttempt{result, err}
		}()
	}
	close(start)
	var winner store.Link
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
	assertReplacementLinks(t, repo, admin, project.ID, anchor.ID, "outbound", winner)
	assertReplacementLinks(t, repo, admin, project.ID, unrelated.ID, "outbound", unrelatedLink)
	assertReplacementAudit(t, db, admin, project.ID, anchor.ID, []string{"work_item.linked", "work_item.unlinked", "work_item.linked"}, oldLink, oldLink, winner)

	// Inbound replacement counts on the target side, and the other end still has its own cap.
	target := makeRecord("bug", "被指向的缺陷", "")
	oldSource := makeRecord("bug", "原来指向的缺陷", "")
	newSource := makeRecord("bug", "新指向的缺陷", "")
	occupiedSource := makeRecord("bug", "已有另一条关联的缺陷", "")
	otherTarget := makeRecord("bug", "另一条关联的目标", "")
	inboundOld := storeReplacementTestLink(t, repo, admin, project.ID, replacementInboundRelation, oldSource.ID, target.ID)
	inboundOther := storeReplacementTestLink(t, repo, admin, project.ID, replacementInboundRelation, occupiedSource.ID, otherTarget.ID)
	inbound := workitemfixture.ReplaceLinkInput{Direction: "inbound", AnchorID: target.ID, PreviousID: oldSource.ID,
		ReplacementID: occupiedSource.ID, ExpectedConfigRevision: updated.Revision}
	_, err = workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(admin), project.ID, replacementInboundRelation, inbound, "occupied-source")
	requireDomainError(t, err, http.StatusConflict, "relation_limit")
	assertReplacementLinks(t, repo, admin, project.ID, target.ID, "inbound", inboundOld)
	inbound.ReplacementID = newSource.ID
	inboundNew, err := workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(admin), project.ID, replacementInboundRelation, inbound, "replace-inbound")
	must(t, err)
	if inboundNew != (store.Link{RelationID: replacementInboundRelation, SourceID: newSource.ID, TargetID: target.ID}) {
		t.Fatalf("inbound replacement reversed endpoints: %+v", inboundNew)
	}
	assertReplacementLinks(t, repo, admin, project.ID, target.ID, "inbound", inboundNew)
	assertReplacementLinks(t, repo, admin, project.ID, otherTarget.ID, "inbound", inboundOther)
	_, err = workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(admin), project.ID, "many", inbound, "not-single")
	requireDomainError(t, err, http.StatusBadRequest, "relation_not_single_valued")
}

func assertReplacementAudit(t *testing.T, db *sql.DB, admin store.Principal, projectID, sourceID string, topics []string, links ...store.Link) {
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
		var link store.Link
		var event eventkit.SubscriptionEvent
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

func exerciseApplicationLinkReplacement(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, revision := createReplacementTestProject(t, repo, admin, "应用替换关联和授权检查", false)
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
	must(t, err)
	credential := installLinkTestApplication(t, repo, admin, project, "替换单值关联应用", "viewer",
		[]string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	app := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite})
	writeOnly := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsWrite})
	viewer := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsRead})
	const key = "same-key-different-operations-and-actors"
	seed := func(creator store.Principal, title, createKey string) (store.Record, store.Record, store.Record) {
		t.Helper()
		anchor := createReplacementRecord(t, repo, creator, project.ID, "bug", title, "", createKey)
		old := createReplacementRecord(t, repo, creator, project.ID, "requirement", title+"·原需求", "urgent", "")
		replacement := createReplacementRecord(t, repo, creator, project.ID, "requirement", title+"·新需求", "urgent", "")
		storeReplacementTestLink(t, repo, admin, project.ID, replacementSelectorRelation, anchor.ID, old.ID)
		return anchor, old, replacement
	}
	anchor, old, replacement := seed(admin, "应用替换的缺陷", "")
	otherAnchor, otherOld, otherReplacement := seed(member, "成员替换的缺陷", key)
	latest := createReplacementRecord(t, repo, admin, project.ID, "requirement", "后来替换成的需求", "urgent", "")
	input := workitemfixture.ReplaceLinkInput{Direction: "outbound", AnchorID: anchor.ID, PreviousID: old.ID, ReplacementID: replacement.ID, ExpectedConfigRevision: revision}
	command := func(actor store.Principal, input workitemfixture.ReplaceLinkInput, key string) (store.Link, error) {
		return workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(actor), project.ID, replacementSelectorRelation, input, key)
	}
	_, err = command(app, input, key)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID, "editor")
	must(t, err)
	_, err = command(viewer, input, key)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	_, err = command(writeOnly, input, key)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	createdByApp := createReplacementRecord(t, repo, app, project.ID, "bug", "应用用相同键创建其他工作项", "", key)
	setSelectorRestricted := func(restricted bool) {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=CASE WHEN $3::boolean THEN ARRAY['developer'] ELSE '{}'::text[] END
			WHERE (tenant_id,project_id,type_id,id)=($1,$2,'requirement','priority')`, admin.TenantID, project.ID, restricted)
		must(t, err)
	}
	// A current published configuration rejects protected selectors. Simulate a materialized legacy policy.
	setSelectorRestricted(true)
	_, err = command(app, input, key)
	requireDomainError(t, err, http.StatusForbidden, "record_field_read_forbidden")
	setSelectorRestricted(false)
	oldLink := store.Link{RelationID: replacementSelectorRelation, SourceID: anchor.ID, TargetID: old.ID}
	assertReplacementLinks(t, repo, admin, project.ID, anchor.ID, "outbound", oldLink)
	appResult, err := command(app, input, key)
	must(t, err)
	_, err = command(writeOnly, input, key)
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	if appResult != (store.Link{RelationID: replacementSelectorRelation, SourceID: anchor.ID, TargetID: replacement.ID}) || createdByApp.ID == "" {
		t.Fatalf("create and replace collided in the application's receipt scope: %+v %+v", appResult, createdByApp)
	}
	memberInput := input
	memberInput.AnchorID, memberInput.PreviousID, memberInput.ReplacementID = otherAnchor.ID, otherOld.ID, otherReplacement.ID
	memberResult, err := command(member, memberInput, key)
	must(t, err)
	if memberResult != (store.Link{RelationID: replacementSelectorRelation, SourceID: otherAnchor.ID, TargetID: otherReplacement.ID}) {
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
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, old.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, old.ID), true)
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.Modules = []store.Module{{ID: "bugs", TypeID: "bug", Name: "已有回执不受无关配置影响"}}
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	got, err := command(app, input, key)
	must(t, err)
	if got != appResult {
		t.Fatalf("replay returned current state instead of the originally committed edge: got %+v, want %+v", got, appResult)
	}
	assertReplacementLinks(t, repo, admin, project.ID, anchor.ID, "outbound", newLink)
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
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, replacement.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, replacement.ID), true)
	must(t, err)
	_, err = command(app, input, key)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, replacement.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, replacement.ID), false)
	must(t, err)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = command(app, input, key)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID, "editor")
	must(t, err)

	draft, err := definitionFixtureDraft(ctx, repo, admin, project.SpaceID)
	must(t, err)
	for i := range draft.Types {
		if draft.Types[i].ID == "requirement" {
			draft.Types[i].Visibility = "participants"
		}
	}
	release := publishDefinitionFixture(t, repo, admin, project.SpaceID, draft)
	config, err = definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, release.Revision)
	must(t, err)
	_, err = command(app, input, key)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	assertReplacementLinks(t, repo, admin, project.ID, anchor.ID, "outbound", newLink)
}

func exerciseLinkReplacementRollback(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	project, revision := createReplacementTestProject(t, repo, admin, "关联替换事务回滚", true)
	anchor := createReplacementRecord(t, repo, admin, project.ID, "bug", "原边应保存", "", "")
	old := createReplacementRecord(t, repo, admin, project.ID, "requirement", "保留的需求", "urgent", "")
	replacement := createReplacementRecord(t, repo, admin, project.ID, "requirement", "重试后的需求", "urgent", "")
	oldLink := storeReplacementTestLink(t, repo, admin, project.ID, replacementSelectorRelation, anchor.ID, old.ID)
	input := workitemfixture.ReplaceLinkInput{Direction: "outbound", AnchorID: anchor.ID, PreviousID: old.ID,
		ReplacementID: replacement.ID, ExpectedConfigRevision: revision}
	const key = "retry-after-outbox-failure"
	// Reject only the linked half's outbox insertion after the unlink and new audit are written.
	_, err := db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT s19_reject_replacement_link
		CHECK (event_type <> 'work_item.linked') NOT VALID`)
	must(t, err)
	_, replaceErr := workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(admin), project.ID, replacementSelectorRelation, input, key)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT s19_reject_replacement_link`)
	must(t, err)
	var pgError *pgconn.PgError
	if !errors.As(replaceErr, &pgError) || pgError.Code != "23514" || pgError.ConstraintName != "s19_reject_replacement_link" {
		t.Fatalf("replacement should fail on the final linked outbox insert, got %v", replaceErr)
	}
	assertReplacementLinks(t, repo, admin, project.ID, anchor.ID, "outbound", oldLink)
	assertReplacementAudit(t, db, admin, project.ID, anchor.ID, []string{"work_item.linked"}, oldLink)
	var audits, receipts int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id)=($1,$2) AND resource_type='record_link'),
		(SELECT count(*) FROM idempotency_keys WHERE (tenant_id,project_id,key)=($1,$2,$3))`,
		admin.TenantID, project.ID, key).Scan(&audits, &receipts))
	if audits != 1 || receipts != 0 {
		t.Fatalf("failed replacement leaked audit or receipt: %d events, %d receipts", audits, receipts)
	}
	newLink, err := workItemServiceForTest(repo).ReplaceLink(ctx, workItemActorForTest(admin), project.ID, replacementSelectorRelation, input, key)
	must(t, err)
	if newLink != (store.Link{RelationID: replacementSelectorRelation, SourceID: anchor.ID, TargetID: replacement.ID}) {
		t.Fatalf("retry after transaction rollback returned unexpected edge: %+v", newLink)
	}
	assertReplacementLinks(t, repo, admin, project.ID, anchor.ID, "outbound", newLink)
	assertReplacementAudit(t, db, admin, project.ID, anchor.ID,
		[]string{"work_item.linked", "work_item.unlinked", "work_item.linked"}, oldLink, oldLink, newLink)
}
