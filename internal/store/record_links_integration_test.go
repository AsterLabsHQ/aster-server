package store_test

import (
	"bytes"
	"cmp"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/openplatformfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func createLinkTestProject(t *testing.T, repo *store.Store, owner store.Principal, name string) store.Project {
	t.Helper()
	ctx := t.Context()
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), name)
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Types = append(draft.Types, store.ProjectWorkItemType{ID: "private-case", Key: "private-case", Name: "仅参与者案件",
		Visibility: "participants", RoleIDs: []string{"qa"}})
	draft.Relations = append(draft.Relations,
		store.Relation{ID: "aa_private", Name: "受限案件", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "private-case"},
		store.Relation{ID: "ab_archive", Name: "历史需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement"},
		store.Relation{ID: "yy_related", Name: "类似缺陷", ReverseName: "被关联缺陷", SourceTypeID: "bug", TargetTypeID: "bug"},
		store.Relation{ID: "zz_secondary", Name: "次要缺陷", ReverseName: "次要关联", SourceTypeID: "bug", TargetTypeID: "bug"},
	)
	release := publishDefinitionFixture(t, repo, owner, space.ID, draft)
	project, err := createProjectFromDefinition(ctx, repo, owner, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
	must(t, err)
	return project
}

func exerciseRecordLinkPages(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	project := createLinkTestProject(t, repo, admin, "工作项关联分页")
	member := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.MemberID, "editor")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	makeRecord := func(kind, title string, eligible bool) store.Record {
		t.Helper()
		input := store.CreateRecordInput{Title: title, TypeID: kind}
		if kind == "requirement" {
			input.Values = map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)}
		}
		if eligible {
			roleID := "qa"
			if kind == "requirement" {
				roleID = "developer"
			}
			input.RoleAssignments = map[string][]string{roleID: {member.MemberID}}
		}
		record, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	anchor := makeRecord("bug", "关联起点", false)
	peerA, peerB := makeRecord("bug", "同标题工作项", false), makeRecord("bug", "同标题工作项", false)
	private := makeRecord("private-case", "未获参与权限", false)
	participating := makeRecord("private-case", "有实例角色的项目成员可见", true)
	archived := makeRecord("requirement", "归档关联项目标", false)
	eligible := makeRecord("requirement", "具备筛选字段角色", true)
	selectorHidden := makeRecord("requirement", "无筛选字段角色", false)
	link := func(id, source, target string) store.Link {
		t.Helper()
		added, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.CreateLinkInput{RelationID: id, SourceID: source, TargetID: target})
		must(t, err)
		return added
	}
	link("aa_private", anchor.ID, private.ID)
	memberOnly := link("aa_private", anchor.ID, participating.ID)
	link("ab_archive", anchor.ID, archived.ID)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	eligibleEdge := link("issue_requirement", anchor.ID, eligible.ID)
	otherSelector := link("issue_requirement", anchor.ID, selectorHidden.ID)
	visible := []store.Link{eligibleEdge, otherSelector, link("yy_related", anchor.ID, peerA.ID),
		link("yy_related", anchor.ID, peerB.ID), link("yy_related", peerA.ID, anchor.ID), link("zz_secondary", anchor.ID, peerA.ID)}
	order := func(a, b store.Link) int {
		if result := cmp.Compare(a.RelationID, b.RelationID); result != 0 {
			return result
		}
		if result := cmp.Compare(a.SourceID, b.SourceID); result != 0 {
			return result
		}
		return cmp.Compare(a.TargetID, b.TargetID)
	}
	slices.SortFunc(visible, order)
	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, repo, admin, project, "关联读取应用", "viewer", scopes)
	app := issueEventTestPrincipal(t, repo, credential, nil)
	writeOnly := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsWrite})
	read := func(actor store.Principal, itemID string, input workitemfixture.RecordLinkQueryInput) workitemfixture.RecordLinkPage {
		t.Helper()
		page, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(actor), project.ID, itemID, input)
		must(t, err)
		if page.Items == nil || page.ConfigRevision < 1 {
			t.Fatalf("link page lacks items or revision: %+v", page)
		}
		return page
	}
	assertItems := func(page workitemfixture.RecordLinkPage, want []store.Link) {
		t.Helper()
		if len(page.Items) != len(want) {
			t.Fatalf("unexpected number of links: %+v, want %+v", page.Items, want)
		}
		for i, item := range page.Items {
			target, direction := want[i].TargetID, "outbound"
			if want[i].TargetID == anchor.ID {
				target, direction = want[i].SourceID, "inbound"
			}
			if item.Link != want[i] || item.Direction != direction || item.Record.ID != target || item.Record.Title == "" || item.Record.Status == "" || item.Record.Revision < 1 {
				t.Fatalf("unscoped or wrong counterpart for link: %+v, want %+v %s", item, want[i], direction)
			}
		}
	}
	assertItems(read(app, anchor.ID, workitemfixture.RecordLinkQueryInput{}), visible)
	assertItems(read(member, anchor.ID, workitemfixture.RecordLinkQueryInput{}), append([]store.Link{memberOnly}, visible...))
	assertItems(read(app, anchor.ID, workitemfixture.RecordLinkQueryInput{RelationID: "yy_related", Direction: "inbound"}), []store.Link{
		{RelationID: "yy_related", SourceID: peerA.ID, TargetID: anchor.ID},
	})
	outbound := slices.DeleteFunc(slices.Clone(visible), func(link store.Link) bool { return link.TargetID == anchor.ID })
	assertItems(read(app, anchor.ID, workitemfixture.RecordLinkQueryInput{Direction: "outbound"}), outbound)
	assertItems(read(app, anchor.ID, workitemfixture.RecordLinkQueryInput{RelationID: "relation-not-configured"}), nil)
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(writeOnly), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")
	for _, hidden := range []store.Record{participating, archived} {
		_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(app), project.ID, hidden.ID, workitemfixture.RecordLinkQueryInput{})
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	if owned := read(member, participating.ID, workitemfixture.RecordLinkQueryInput{}); len(owned.Items) != 1 || owned.Items[0].Record.ID != anchor.ID || owned.Items[0].Direction != "inbound" {
		t.Fatalf("member lost links from an authorized participant-only anchor: %+v", owned)
	}

	request := workitemfixture.RecordLinkQueryInput{Limit: 1, Direction: "both"}
	first := read(app, anchor.ID, request)
	assertItems(first, visible[:1])
	if first.NextCursor == "" {
		t.Fatal("hidden/archived edges before the limit prevented visible pagination")
	}
	for i, cursor := 1, first.NextCursor; i < len(visible); i++ {
		page := read(app, anchor.ID, workitemfixture.RecordLinkQueryInput{Limit: 1, Cursor: cursor})
		assertItems(page, visible[i:i+1])
		if (i < len(visible)-1) != (page.NextCursor != "") {
			t.Fatalf("page cursor did not match the remaining visible links: %+v", page)
		}
		cursor = page.NextCursor
	}
	request.Cursor = first.NextCursor
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(viewer), project.ID, anchor.ID, request)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(app), project.ID, peerA.ID, request)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	for _, changed := range []workitemfixture.RecordLinkQueryInput{
		{Cursor: first.NextCursor, Direction: "outbound"}, {Cursor: first.NextCursor, RelationID: "yy_related"}, {Cursor: "not-a-valid-cursor"},
	} {
		_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(app), project.ID, anchor.ID, changed)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	}
	other := createLinkTestProject(t, repo, admin, "相同关联标识的隔离项目")
	// IDs are local to the project. Make only the cursor's project differ.
	peer, err := createRecordForTest(repo, ctx, admin, other.ID, store.CreateRecordInput{TypeID: "bug", Title: "为隔离项目生成流程快照"}, "")
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO records (tenant_id,project_id,id,type_id,title,status,config_revision,flow_key)
		SELECT tenant_id,project_id,$3,type_id,'其他项目同一标识',status,config_revision,flow_key FROM records
		WHERE (tenant_id,project_id,id)=($1,$2,$4)`, admin.TenantID, other.ID, anchor.ID, peer.ID)
	must(t, err)
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(app), other.ID, anchor.ID, request)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, other.ID, "viewer")
	must(t, err)
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(app), other.ID, anchor.ID, request)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	isolated, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(app), other.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{})
	must(t, err)
	if len(isolated.Items) != 0 {
		t.Fatalf("same local ID exposed another project's links: %+v", isolated)
	}
	foreign := otherTenantAdmin(t, db)
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(foreign), project.ID, anchor.ID, workitemfixture.RecordLinkQueryInput{})
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.Modules = []store.Module{{ID: "links", TypeID: "bug", Name: "新版导航"}}
	published, err := definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(app), project.ID, anchor.ID, request)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	if page := read(app, anchor.ID, workitemfixture.RecordLinkQueryInput{}); page.ConfigRevision != published.Revision {
		t.Fatalf("fresh page did not expose new config revision: %+v", page)
	}
	// A valid publication refuses protected selectors. Verify fail-closed behavior for a materialized legacy case.
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=ARRAY['developer']
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'requirement','priority')`, admin.TenantID, project.ID)
	must(t, err)
	selectorQuery := workitemfixture.RecordLinkQueryInput{RelationID: "issue_requirement", Limit: 1}
	assertItems(read(app, anchor.ID, selectorQuery), nil)
	assertItems(read(member, anchor.ID, selectorQuery), []store.Link{eligibleEdge})
	if page := read(member, anchor.ID, selectorQuery); page.NextCursor != "" {
		t.Fatalf("inaccessible selector edge inflated visible pagination: %+v", page)
	}
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids='{}'::text[]
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'requirement','priority')`, admin.TenantID, project.ID)
	must(t, err)
	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID))
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(app), project.ID, anchor.ID, request)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
}

func installLinkTestApplication(t *testing.T, repo *store.Store, owner store.Principal, project store.Project, name, role string, scopes []string) openplatformfixture.ApplicationInstallationCredential {
	t.Helper()
	ctx := t.Context()
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	app, err := openPlatformTestService(repo).CreateApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.CreateApplicationInput{Name: name, Visibility: "private", Scopes: scopes})
	must(t, err)
	credential, err := openPlatformTestService(repo).InstallApplication(ctx, openPlatformSubject(owner), owner.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	_, err = openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(owner), owner.RequestID, credential.Installation.ID, project.ID, role)
	must(t, err)
	return credential
}

func exerciseApplicationLinkEvents(t *testing.T, db *sql.DB, repo *store.Store, admin store.Principal) {
	t.Helper()
	ctx := t.Context()
	project := createLinkTestProject(t, repo, admin, "应用关联审计与同步")
	createRecord := func(typeID, title, priority string) store.Record {
		t.Helper()
		input := store.CreateRecordInput{Title: title, TypeID: typeID}
		if priority != "" {
			value, err := json.Marshal(priority)
			must(t, err)
			input.Values = map[string]json.RawMessage{"priority": value}
		}
		record, err := createRecordForTest(repo, ctx, admin, project.ID, input, "")
		must(t, err)
		return record
	}
	anchor := createRecord("bug", "同步源", "")
	peer := createRecord("bug", "普通目标", "")
	archived := createRecord("bug", "出站后归档的目标", "")
	legacy := createRecord("bug", "旧版出站记录的目标", "")
	private := createRecord("private-case", "发布关联时受限的目标", "")
	eligible := createRecord("requirement", "通过筛选的需求", "urgent")
	eligibleAbsent := createRecord("requirement", "还未关联的需求", "urgent")
	ineligible := createRecord("requirement", "未通过筛选的需求", "normal")
	link := func(relationID string, target store.Record) store.Link {
		return store.Link{RelationID: relationID, SourceID: anchor.ID, TargetID: target.ID}
	}
	appLink, humanLink := link("yy_related", peer), link("zz_secondary", peer)
	privateLink, archivedLink, legacyLink := link("aa_private", private), link("yy_related", archived), link("yy_related", legacy)
	selectorLink := link("issue_requirement", eligible)
	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite,
		store.ApplicationScopeEventsRead, openplatformfixture.ApplicationScopeEventsManage}
	credential := installLinkTestApplication(t, repo, admin, project, "关联同步应用", "viewer", scopes)
	app := issueEventTestPrincipal(t, repo, credential, nil)
	write := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsWrite})
	read := issueEventTestPrincipal(t, repo, credential, []string{store.ApplicationScopeWorkItemsRead})
	assertDenied := func(actor store.Principal, edge store.Link, status int, code string) {
		t.Helper()
		_, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(actor), project.ID, edge)
		requireDomainError(t, err, status, code)
		requireDomainError(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(actor), project.ID, edge), status, code)
	}
	add := func(actor store.Principal, edge store.Link) {
		t.Helper()
		got, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(actor), project.ID, edge)
		must(t, err)
		if got != edge {
			t.Fatalf("wrong saved relation: %+v, want %+v", got, edge)
		}
	}
	assertDenied(write, appLink, http.StatusForbidden, "project_read_only")
	_, err := openPlatformTestService(repo).SetApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID, "editor")
	must(t, err)
	assertDenied(read, appLink, http.StatusForbidden, "insufficient_scope")
	assertDenied(write, privateLink, http.StatusNotFound, "record_not_found")
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(write), project.ID, link("issue_requirement", ineligible))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_link_category")
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(write), project.ID, link("yy_related", eligible))
	requireDomainError(t, err, http.StatusBadRequest, "invalid_link_type")
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(write), project.ID, link("absent-relation", peer))
	requireDomainError(t, err, http.StatusBadRequest, "unknown_relation")

	subscriptionInput := openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID,
		EventTypes: []string{"work_item.linked", "work_item.unlinked"},
	}
	subscription, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(app), subscriptionInput)
	must(t, err)
	must(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(write), project.ID, appLink))
	add(write, appLink)
	add(write, appLink)
	must(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(write), project.ID, appLink))
	must(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(write), project.ID, appLink))
	add(admin, humanLink)
	add(admin, privateLink)
	add(admin, archivedLink)
	_, err = setWorkItemArchived(repo, ctx, admin, project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	assertDenied(write, archivedLink, http.StatusNotFound, "record_not_found")
	assertDenied(write, privateLink, http.StatusNotFound, "record_not_found")
	add(admin, selectorLink)
	add(admin, legacyLink)
	result, err := db.ExecContext(ctx, `UPDATE event_outbox SET customer_visible=true, customer_payload=NULL
		WHERE tenant_id=$1 AND project_id=$2 AND event_type='work_item.linked' AND payload #>> '{data,targetId}'=$3`,
		admin.TenantID, project.ID, legacy.ID)
	must(t, err)
	updated, err := result.RowsAffected()
	must(t, err)
	if updated != 1 {
		t.Fatalf("expected one simulated pre-029 outbox entry, changed %d", updated)
	}

	var appResourceID, humanResourceID string
	var appEvents, appResourceCount, humanEvents int
	err = db.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT resource_id),COALESCE(min(resource_id::text),'')
		FROM audit_events WHERE tenant_id=$1 AND project_id=$2 AND resource_type='record_link'
		AND actor_member_id IS NULL AND actor_application_id=$3 AND actor_installation_id=$4
		AND details #>> '{relationId}'='yy_related' AND details #>> '{targetId}'=$5
		AND event_type IN ('work_item.linked','work_item.unlinked')`, admin.TenantID, project.ID,
		credential.Installation.ApplicationID, credential.Installation.ID, peer.ID).Scan(&appEvents, &appResourceCount, &appResourceID)
	must(t, err)
	err = db.QueryRowContext(ctx, `SELECT count(*),COALESCE(min(resource_id::text),'')
		FROM audit_events WHERE tenant_id=$1 AND project_id=$2 AND resource_type='record_link'
		AND actor_member_id=$3 AND actor_application_id IS NULL AND actor_installation_id IS NULL
		AND details #>> '{relationId}'='zz_secondary' AND event_type='work_item.linked'`,
		admin.TenantID, project.ID, admin.MemberID).Scan(&humanEvents, &humanResourceID)
	must(t, err)
	if appEvents != 2 || appResourceCount != 1 || humanEvents != 1 || appResourceID == "" || humanResourceID == "" || appResourceID == humanResourceID {
		t.Fatalf("relation audits were duplicated or confused between actors: app %d/%d/%s, human %d/%s", appEvents, appResourceCount, appResourceID, humanEvents, humanResourceID)
	}

	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids=ARRAY['developer']
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'requirement','priority')`, admin.TenantID, project.ID)
	must(t, err)
	assertDenied(write, selectorLink, http.StatusForbidden, "record_field_read_forbidden")
	assertDenied(write, link("issue_requirement", eligibleAbsent), http.StatusForbidden, "record_field_read_forbidden")

	assertEvent := func(event eventkit.SubscriptionEvent, edge store.Link, topic, resourceID string, actor eventkit.SubscriptionEventActor) {
		t.Helper()
		if event.Type != topic || event.TenantID != admin.TenantID || event.ProjectID != project.ID || event.Resource.Type != "record_link" ||
			event.Resource.ID == "" || event.Resource.Revision != 0 || (resourceID != "" && event.Resource.ID != resourceID) || event.Actor == nil || *event.Actor != actor || len(event.Data) != 3 {
			t.Fatalf("unexpected public link event: %+v", event)
		}
		for field, want := range map[string]string{"relationId": edge.RelationID, "sourceId": edge.SourceID, "targetId": edge.TargetID} {
			var got string
			must(t, json.Unmarshal(event.Data[field], &got))
			if got != want {
				t.Fatalf("link event field %q = %q, want %q", field, got, want)
			}
		}
	}
	appActor := eventkit.SubscriptionEventActor{Kind: "application", ApplicationID: credential.Installation.ApplicationID, InstallationID: credential.Installation.ID}
	memberActor := eventkit.SubscriptionEventActor{Kind: "member"}
	assertPublicFeed := func(count int) openplatformfixture.EventFeedPage {
		t.Helper()
		page, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{})
		must(t, err)
		if len(page.Items) != count || page.HasMore || page.NextCursor == "" {
			t.Fatalf("wanted exactly %d visible link events: %+v", count, page)
		}
		assertEvent(page.Items[0], appLink, "work_item.linked", appResourceID, appActor)
		assertEvent(page.Items[1], appLink, "work_item.unlinked", appResourceID, appActor)
		assertEvent(page.Items[2], humanLink, "work_item.linked", humanResourceID, memberActor)
		return page
	}
	previous := assertPublicFeed(3)
	_, err = db.ExecContext(ctx, `UPDATE field_defs SET read_role_ids='{}'::text[]
		WHERE (tenant_id,project_id,type_id,id)=($1,$2,'requirement','priority')`, admin.TenantID, project.ID)
	must(t, err)
	draft, err := definitionFixtureDraft(ctx, repo, admin, project.SpaceID)
	must(t, err)
	for i := range draft.Types {
		if draft.Types[i].ID == "private-case" {
			draft.Types[i].Visibility = "project"
		}
	}
	release := publishDefinitionFixture(t, repo, admin, project.SpaceID, draft)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, config.Revision, release.Revision)
	must(t, err)
	refreshed := assertPublicFeed(4)
	assertEvent(refreshed.Items[3], selectorLink, "work_item.linked", "", memberActor)
	resumed, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: previous.NextCursor})
	must(t, err)
	if len(resumed.Items) != 1 || resumed.HasMore || resumed.NextCursor == "" || resumed.Items[0].ID != refreshed.Items[3].ID {
		t.Fatalf("ordinary continuation did not deliver only the newly readable relation event: %+v", resumed)
	}
	assertEvent(resumed.Items[0], selectorLink, "work_item.linked", refreshed.Items[3].Resource.ID, memberActor)
	tail, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: resumed.NextCursor})
	must(t, err)
	if len(tail.Items) != 0 || tail.HasMore {
		t.Fatalf("ordinary continuation delivered the relation event twice: %+v", tail)
	}

	subscriptionInput.EndpointURL = "https://events.example.test/record-links"
	subscriptionInput.SigningSeed = bytes.Repeat([]byte{0x18}, 32)
	webhook, err := openPlatformTestService(repo).CreateEventSubscription(ctx, openPlatformEventActor(app), subscriptionInput)
	must(t, err)
	prepared, err := openPlatformTestService(repo).PrepareWebhookVerification(ctx, openPlatformEventActor(app), webhook.ID)
	must(t, err)
	_, err = openPlatformTestService(repo).ActivateVerifiedWebhook(ctx, openPlatformEventActor(app), prepared)
	must(t, err)
	must(t, workItemServiceForTest(repo).DeleteLink(ctx, workItemActorForTest(write), project.ID, selectorLink))
	_, err = updateRecordForTest(repo, ctx, write, project.ID, eligible.ID, store.UpdateRecordInput{
		Revision: eligible.Revision, Values: map[string]json.RawMessage{"priority": json.RawMessage(`"normal"`)},
	})
	must(t, err)
	removed, err := openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{Cursor: refreshed.NextCursor})
	must(t, err)
	if len(removed.Items) != 1 {
		t.Fatalf("changing a readable selector after unlink should preserve that unlink signal: %+v", removed)
	}
	assertEvent(removed.Items[0], selectorLink, "work_item.unlinked", refreshed.Items[3].Resource.ID, appActor)
	job, err := openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if job == nil || job.SubscriptionID != webhook.ID || job.Event.ID != removed.Items[0].ID {
		t.Fatalf("webhook did not enqueue the same unlink signal as the pull feed: %+v", job)
	}
	assertEvent(job.Event, selectorLink, "work_item.unlinked", refreshed.Items[3].Resource.ID, appActor)
	ready, err := openPlatformTestService(repo).CheckWebhookDelivery(ctx, *job)
	must(t, err)
	if !ready {
		t.Fatal("a readable selector value change invalidated a leased unlink signal")
	}
	must(t, openPlatformTestService(repo).FinishWebhookDelivery(ctx, *job, openplatformfixture.WebhookDeliveryResult{StatusCode: 204}))
	job, err = openPlatformTestService(repo).LeaseWebhookDelivery(ctx)
	must(t, err)
	if job != nil {
		t.Fatalf("webhook enqueued a historical or duplicate signal: %+v", job)
	}

	must(t, openPlatformTestService(repo).RemoveApplicationProjectGrant(ctx, openPlatformSubject(admin), admin.RequestID, credential.Installation.ID, project.ID))
	assertDenied(write, appLink, http.StatusNotFound, "project_not_found")
	_, err = openPlatformTestService(repo).EventSubscriptionEvents(ctx, openPlatformEventActor(app), subscription.ID, openplatformfixture.EventFeedQuery{})
	requireDomainError(t, err, http.StatusGone, "event_subscription_revoked")
}
