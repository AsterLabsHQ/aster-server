package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/store"
)

func TestSpaceConfigurationAuditOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	inherited := store.Principal{TenantID: owner.TenantID, MemberID: "zhou", RequestID: "audit-private-request-marker"}
	targetAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	member := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	foreign := permissionGroupFixture(t, db, repo, owner)
	must(t, repo.GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	source, err := repo.CreateSpace(ctx, owner, "配置操作记录来源空间")
	must(t, err)
	target, err := repo.CreateSpace(ctx, targetAdmin, "配置操作记录联动空间")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, targetAdmin, target.ID, owner.MemberID, "member")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, source.ID, member.MemberID, "member")
	must(t, err)
	departmentInput := store.OrganizationDirectoryInput{Departments: []store.OrganizationDepartmentInput{
		{Key: "owners", Name: "空间管理员组织", Active: true, MemberIDs: []string{inherited.MemberID}},
	}}
	directory, err := repo.ReplaceOrganizationDirectory(ctx, owner, departmentInput)
	must(t, err)
	_, err = repo.ReplaceSpaceDepartmentGrants(ctx, owner, source.ID, store.SpaceDepartmentGrantsInput{
		AdminDepartmentIDs: []string{directory.Departments[0].ID}, MemberDepartmentIDs: []string{},
	})
	must(t, err)
	settings, err := repo.SpaceSettings(ctx, inherited, source.ID)
	must(t, err)
	settings, err = repo.UpdateSpaceSettings(ctx, inherited, source.ID, store.UpdateSpaceSettingsInput{
		Name: "重命名后的操作记录空间", IconKey: "building", BaseTimeZone: settings.BaseTimeZone, ExpectedRevision: settings.Revision,
	})
	must(t, err)
	group, err := repo.CreateSpaceUserGroup(ctx, inherited, source.ID, store.CreateTenantPermissionGroupInput{
		Name: "制作操作复核", MemberIDs: []string{member.MemberID},
	})
	must(t, err)
	configuration := sampleSpaceConfiguration()
	configuration.Revision = 1
	publishAccessPolicyRelease(t, repo, owner, source.ID, configuration)
	publishAccessPolicyRelease(t, repo, targetAdmin, target.ID, configuration)
	relation, err := repo.CreateCrossSpaceRelation(ctx, owner, source.ID, store.CreateCrossSpaceRelationInput{
		Name: "交付缺陷", ReverseName: "归属需求",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.ID, TypeID: "requirement"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.ID, TypeID: "bug"},
	})
	must(t, err)

	read := func(actor store.Principal, spaceID string, query store.SpaceConfigurationAuditQuery) store.SpaceConfigurationAuditPage {
		t.Helper()
		page, err := repo.SpaceConfigurationAudit(ctx, actor, spaceID, query)
		must(t, err)
		return page
	}
	serializable := func(input any) string {
		t.Helper()
		body, err := json.Marshal(input)
		must(t, err)
		return string(body)
	}
	all := read(owner, source.ID, store.SpaceConfigurationAuditQuery{})
	if len(all.Items) < 5 || strings.Contains(serializable(all), "audit-private-request-marker") || strings.Contains(serializable(all), `"details"`) {
		t.Fatalf("summary did not omit audit payload or request identity: %+v", all)
	}
	one := read(inherited, source.ID, store.SpaceConfigurationAuditQuery{Limit: 1})
	if len(one.Items) != 1 || one.NextCursor == "" {
		t.Fatalf("expected continuation of inherited administrator history: %+v", one)
	}
	_, err = repo.SpaceConfigurationAudit(ctx, owner, source.ID, store.SpaceConfigurationAuditQuery{Limit: 1, Cursor: one.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = repo.SpaceConfigurationAudit(ctx, inherited, source.ID, store.SpaceConfigurationAuditQuery{Limit: 1, Cursor: one.NextCursor, EventType: "space.settings_updated"})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	for _, subject := range []struct {
		actor  store.Principal
		status int
	}{{member, http.StatusForbidden}, {foreign, http.StatusNotFound}, {store.Principal{TenantID: owner.TenantID, AppID: "application"}, http.StatusForbidden}} {
		_, err := repo.SpaceConfigurationAudit(ctx, subject.actor, source.ID, store.SpaceConfigurationAuditQuery{})
		requireStatus(t, err, subject.status)
	}

	results := read(owner, source.ID, store.SpaceConfigurationAuditQuery{EventType: "space.settings_updated", ActorMemberID: inherited.MemberID})
	if len(results.Items) != 1 {
		t.Fatalf("settings/actor filters did not identify exactly one event: %+v", results)
	}
	settingEvent := results.Items[0]
	if settingEvent.Actor.Kind != "member" || settingEvent.Actor.MemberID != inherited.MemberID || settingEvent.Actor.Name == "" ||
		settingEvent.Resource == nil || settingEvent.Resource.ID != source.ID || settingEvent.Resource.Revision != settings.Revision {
		t.Fatalf("settings audit lost persisted resource or actor: %+v", settingEvent)
	}
	// Event delivery retention must not erase the resource from configuration history.
	_, err = db.ExecContext(ctx, `DELETE FROM space_config_outbox WHERE event_id=$1`, settingEvent.ID)
	must(t, err)
	detail, err := repo.SpaceConfigurationAuditEvent(ctx, owner, source.ID, settingEvent.ID)
	must(t, err)
	if detail.Resource == nil || detail.Resource.Revision != settings.Revision || !strings.Contains(serializable(detail.Details), settings.Name) {
		t.Fatalf("settings detail cannot trace the change after outbox pruning: %+v", detail)
	}
	_, err = repo.SpaceConfigurationAuditEvent(ctx, targetAdmin, target.ID, settingEvent.ID)
	requireDomainError(t, err, http.StatusNotFound, "space_configuration_audit_event_not_found")

	groupResults := read(owner, source.ID, store.SpaceConfigurationAuditQuery{EventType: "space.user_group_created"})
	if len(groupResults.Items) != 1 || groupResults.Items[0].Resource == nil || groupResults.Items[0].Resource.ID != group.ID {
		t.Fatalf("missing custom-group audit: %+v", groupResults)
	}
	groupEventID := groupResults.Items[0].ID
	// A stale producer can put arbitrary data in its private snapshot. The admin
	// API may return the current contract's group fields and no unknown entries.
	_, err = db.ExecContext(ctx, `UPDATE space_config_audit_events SET details=jsonb_set(details,'{after,privateSentinel}','"must-not-appear"')
		|| '{"apiToken":"must-not-appear"}'::jsonb WHERE id=$1`, groupEventID)
	must(t, err)
	groupAudit, err := repo.SpaceConfigurationAuditEvent(ctx, owner, source.ID, groupEventID)
	must(t, err)
	groupJSON := serializable(groupAudit.Details)
	if !strings.Contains(groupJSON, group.Name) || strings.Contains(groupJSON, "must-not-appear") {
		t.Fatalf("group history proof is missing or exposes unknown metadata: %s", groupJSON)
	}

	mirrored := read(targetAdmin, target.ID, store.SpaceConfigurationAuditQuery{EventType: "space.cross_space_relation_proposed"})
	if len(mirrored.Items) != 1 || mirrored.Items[0].Actor.Kind != "cross_space" || mirrored.Items[0].Actor.MemberID != "" || mirrored.Items[0].Actor.Name != "" ||
		mirrored.Items[0].Resource == nil || mirrored.Items[0].Resource.ID != relation.ID {
		t.Fatalf("mirror hid the operation or exposed the outside actor: %+v", mirrored)
	}
	mirrorDetails, err := repo.SpaceConfigurationAuditEvent(ctx, targetAdmin, target.ID, mirrored.Items[0].ID)
	must(t, err)
	if strings.Contains(serializable(mirrorDetails), owner.MemberID) {
		t.Fatal("mirrored detail identified the member from the other space")
	}
	filtered := read(targetAdmin, target.ID, store.SpaceConfigurationAuditQuery{EventType: "space.cross_space_relation_proposed", ActorMemberID: owner.MemberID})
	if len(filtered.Items) != 0 {
		t.Fatalf("actor filter disclosed a redacted cross-space actor: %+v", filtered)
	}

	when := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	_, err = db.ExecContext(ctx, `INSERT INTO space_config_audit_events
		(id,tenant_id,space_id,actor_member_id,request_id,event_type,details,occurred_at)
		VALUES ('audit-tie-a',$1,$2,$3,'private-a','space.unrecognized_settings','{"apiToken":"unknown-private"}',$4),
		       ('audit-tie-b',$1,$2,$3,'private-b','space.unrecognized_settings','{"apiToken":"unknown-private"}',$4)`, owner.TenantID, source.ID, owner.MemberID, when)
	must(t, err)
	end := when.Add(time.Second)
	query := store.SpaceConfigurationAuditQuery{Limit: 1, EventType: "space.unrecognized_settings", From: &when, To: &end}
	first := read(owner, source.ID, query)
	query.Cursor = first.NextCursor
	second := read(owner, source.ID, query)
	if len(first.Items) != 1 || first.Items[0].ID != "audit-tie-b" || len(second.Items) != 1 || second.Items[0].ID != "audit-tie-a" || second.NextCursor != "" {
		t.Fatalf("same-time pagination skipped or duplicated events: first=%+v second=%+v", first, second)
	}
	legacy, err := repo.SpaceConfigurationAuditEvent(ctx, owner, source.ID, "audit-tie-a")
	must(t, err)
	if legacy.Resource != nil || len(legacy.Details) != 0 || strings.Contains(serializable(legacy), "unknown-private") {
		t.Fatalf("unknown historical event should stay metadata-only: %+v", legacy)
	}
	query.Cursor = ""
	query.From, query.To = nil, &when
	if page := read(owner, source.ID, query); len(page.Items) != 0 {
		t.Fatalf("exclusive upper time bound returned matching rows: %+v", page)
	}

	departments := slices.Clone(departmentInput.Departments)
	departments[0].MemberIDs = []string{}
	_, err = repo.ReplaceOrganizationDirectory(ctx, owner, store.OrganizationDirectoryInput{Revision: directory.Revision, Departments: departments})
	must(t, err)
	_, err = repo.SpaceConfigurationAudit(ctx, inherited, source.ID, store.SpaceConfigurationAuditQuery{Limit: 1, Cursor: one.NextCursor})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.SpaceConfigurationAuditEvent(ctx, inherited, source.ID, settingEvent.ID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
}
