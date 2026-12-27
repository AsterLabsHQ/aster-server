package definition_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestOrganizationManagerAudienceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := func(id string) testworld.Actor { return testworld.Actor{TenantID: owner.TenantID, MemberID: id} }
	worker, lead, head, replacement := member("lin"), member("zhou"), member("chen"), member("fang")
	foreign := permissionGroupFixture(t, repo, owner)
	must(t, repo.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	empty, err := repo.Identity.OrganizationDirectory(ctx, testSubject(owner))
	must(t, err)
	if empty.ReportingLines == nil || len(empty.ReportingLines) != 0 || empty.Revision != 0 {
		t.Fatalf("new directory did not expose an empty reporting graph: %+v", empty)
	}
	departments := []identityfixture.OrganizationDepartmentInput{}
	noLines := []identityfixture.OrganizationReportingLine{}
	lines := []identityfixture.OrganizationReportingLine{{MemberID: worker.MemberID, ManagerID: lead.MemberID},
		{MemberID: lead.MemberID, ManagerID: head.MemberID}, {MemberID: replacement.MemberID, ManagerID: head.MemberID},
		{MemberID: owner.MemberID, ManagerID: head.MemberID}}
	for _, bad := range [][]identityfixture.OrganizationReportingLine{
		{{MemberID: worker.MemberID, ManagerID: foreign.MemberID}},
		{{MemberID: worker.MemberID, ManagerID: worker.MemberID}},
		{{MemberID: worker.MemberID, ManagerID: lead.MemberID}, {MemberID: lead.MemberID, ManagerID: worker.MemberID}},
		{{MemberID: worker.MemberID, ManagerID: lead.MemberID}, {MemberID: worker.MemberID, ManagerID: head.MemberID}},
	} {
		_, err := repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Departments: departments, ReportingLines: &bad})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_organization_reporting_lines")
	}
	directory, err := repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Departments: departments, ReportingLines: &lines})
	must(t, err)
	if directory.Revision != 1 || len(directory.ReportingLines) != len(lines) {
		t.Fatalf("reporting graph was not published at revision 1: %+v", directory)
	}
	unchanged, err := repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: departments})
	must(t, err)
	if unchanged.Revision != directory.Revision || !slices.Equal(unchanged.ReportingLines, directory.ReportingLines) {
		t.Fatalf("omitted reporting graph was not preserved: %+v", unchanged)
	}
	_, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{
		Revision: 0, Departments: departments, ReportingLines: &noLines,
	})
	requireDomainError(t, err, http.StatusConflict, "stale_organization_directory_revision")

	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, testSubject(owner), owner.RequestID, identityfixture.CreateTenantPermissionGroupInput{Name: "主管访问范围", MemberIDs: []string{lead.MemberID}})
	must(t, err)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "组织动态权限空间")
	must(t, err)
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForTest(owner), configmodel.CreateTemplateInput{
		Name: "组织动态权限模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	rule := func(selectors ...configmodel.WorkItemManagerAudience) []configmodel.WorkItemVisibilityRule {
		return []configmodel.WorkItemVisibilityRule{{ID: "leaders", Name: "主管可见", Match: "always", ManagersOf: selectors}}
	}
	assignee := configmodel.WorkItemManagerAudience{Source: "assignee", Scope: "direct"}
	creator := configmodel.WorkItemManagerAudience{Source: "creator", Scope: "direct"}
	reviewer := configmodel.WorkItemManagerAudience{Source: "role", RoleID: "reviewer", Scope: "chain"}
	gated := rule(reviewer)
	gated[0].GroupIDs = []string{group.ID}
	conditional := rule(assignee)
	conditional[0].Match = "all"
	conditional[0].Conditions = []configmodel.WorkItemVisibilityCondition{{FieldID: "confidential", Operator: "equals", Value: json.RawMessage("true")}}
	definition := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "assigned", Key: "assigned", Name: "执行人主管", VisibilityRules: rule(assignee),
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "memo", ReadGroupIDs: []string{group.ID}}}},
			{ID: "created", Key: "created", Name: "创建人主管", VisibilityRules: rule(creator)},
			{ID: "reviewed", Key: "reviewed", Name: "评审角色上级链", RoleIDs: []string{"reviewer"}, VisibilityRules: rule(reviewer)},
			{ID: "gated", Key: "gated", Name: "主管并满足用户组", RoleIDs: []string{"reviewer"}, VisibilityRules: gated},
			{ID: "either", Key: "either", Name: "创建人或执行人主管", VisibilityRules: rule(creator, assignee)},
			{ID: "participant-only", Key: "participant-only", Name: "主管并参与项目项", Visibility: "participants", VisibilityRules: rule(assignee)},
			{ID: "conditional", Key: "conditional", Name: "按条件切换主管可见", VisibilityRules: conditional,
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "confidential"}}},
			{ID: "follow-up", Key: "follow-up", Name: "关联评审工作项", VisibilityRules: []configmodel.WorkItemVisibilityRule{{
				ID: "peer", Name: "关联工作项参与人", Match: "always",
				RelatedParticipants: []configmodel.WorkItemRelatedParticipant{{RelationID: "review-follow-up", Direction: "reverse"}},
			}}},
		},
		Fields: []configmodel.ProjectField{{ID: "memo", Key: "memo", Name: "仅权限组可读", Kind: "text"},
			{ID: "confidential", Key: "confidential", Name: "保密", Kind: "boolean"}},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审角色"}},
		Relations: []configmodel.Relation{{ID: "review-follow-up", Name: "关联跟进", ReverseName: "来源评审",
			SourceTypeID: "reviewed", TargetTypeID: "follow-up"}},
	}
	draft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &definition,
	})
	must(t, err)
	release, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: draft.DraftRevision})
	must(t, err)
	project, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{
		Name: "行业无关组织权限验收", SpaceID: space.ID, TemplateID: template.ID, TemplateRevision: release.Revision,
	})
	must(t, err)
	for _, p := range []testworld.Actor{worker, lead, head} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, p.MemberID, "editor")
		must(t, err)
	}
	create := func(kind string, assigned []string, roles map[string][]string, values map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: kind, AssigneeIDs: assigned, RoleAssignments: roles, Values: values,
		}, "")
		must(t, err)
		return item
	}
	assigned := create("assigned", []string{worker.MemberID}, nil, map[string]json.RawMessage{"memo": json.RawMessage(`"内部说明"`)})
	created := create("created", []string{head.MemberID}, nil, nil)
	roles := map[string][]string{"reviewer": {worker.MemberID}}
	reviewed, restricted := create("reviewed", []string{lead.MemberID}, roles, nil), create("gated", nil, roles, nil)
	either := create("either", []string{worker.MemberID}, nil, nil)
	participantOnly := create("participant-only", []string{worker.MemberID}, nil, nil)
	followUp, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "follow-up", Title: "关联主管权限评审", InitialLinks: []workitemmodel.CreateRecordInitialLink{
			{RelationID: "review-follow-up", Direction: "reverse", RecordID: reviewed.ID},
		},
	}, "")
	must(t, err)
	assertRead := func(actor testworld.Actor, row workitemmodel.Record, want bool) workitemmodel.Record {
		t.Helper()
		item, err := repo.WorkItems.Record(ctx, workItemActor(actor), project.ID, row.ID)
		if want {
			must(t, err)
		} else {
			requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		}
		return item
	}
	if item := assertRead(lead, assigned, true); len(item.Values["memo"]) == 0 {
		t.Fatal("allowed manager in field group could not read the field")
	}
	for _, row := range []workitemmodel.Record{created, participantOnly} {
		assertRead(lead, row, false)
	}
	assertRead(lead, either, true)
	assertRead(lead, reviewed, true)
	assertRead(lead, followUp, true)
	assertRead(lead, restricted, true)
	assertRead(head, assigned, false)
	assertRead(head, created, true)
	assertRead(head, reviewed, true)
	assertRead(head, restricted, false)
	assertRead(head, either, true)
	assertRead(worker, assigned, false)
	credential := installLinkTestApplication(t, repo, owner, project, "组织权限应用", "editor",
		[]string{"work_items:read", "events:read", openplatformfixture.ApplicationScopeEventsManage})
	app := issueEventTestPrincipal(t, repo, credential, nil)
	assertRead(app, assigned, false)
	feed, err := repo.OpenPlatform.CreateEventSubscription(ctx, openPlatformEventActor(app), openplatformfixture.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{"work_item.created"},
	})
	must(t, err)
	public := create("conditional", []string{worker.MemberID}, nil, nil)
	initialFeed, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, openPlatformEventActor(app), feed.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(initialFeed.Items) != 1 || initialFeed.Items[0].Resource.ID != public.ID {
		t.Fatalf("unrestricted creation was not visible to its subscriber: %+v", initialFeed)
	}
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(owner), project.ID, public.ID, workitemtx.UpdateRecordTxInput{
		Revision: public.Revision, Values: map[string]json.RawMessage{"confidential": json.RawMessage("true")},
	})
	must(t, err)
	restrictedFeed, err := repo.OpenPlatform.EventSubscriptionEvents(ctx, openPlatformEventActor(app), feed.ID, openplatformfixture.EventFeedQuery{})
	must(t, err)
	if len(restrictedFeed.Items) != 0 {
		t.Fatalf("customer feed replayed an older event after the manager rule took effect: %+v", restrictedFeed)
	}
	assertRead(app, public, false)
	var visibleEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
		WHERE (tenant_id, project_id) = ($1, $2) AND customer_visible AND (payload #>> '{resource,id}') = ANY($3::text[])`,
		owner.TenantID, project.ID, []string{assigned.ID, created.ID, reviewed.ID, restricted.ID, either.ID, participantOnly.ID}).Scan(&visibleEvents))
	if visibleEvents != 0 {
		t.Fatalf("manager-scoped records leaked into %d customer events", visibleEvents)
	}

	config, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
	must(t, err)
	creatorPreview, err := repo.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActor(head), project.ID, workitemfixture.RecordBatchUpdateInput{
		ExpectedConfigRevision: config.Revision, AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Set: []string{head.MemberID, lead.MemberID}},
		Items: []workitemmodel.RecordBatchUpdateItem{{ID: created.ID, Revision: currentWorkItemRevision(t, repo, head, project.ID, created.ID)}},
	})
	must(t, err)
	if !creatorPreview.CanApply || creatorPreview.PreviewHash == "" {
		t.Fatalf("batch preview lost the actual creator when the manager is also assigned: %+v", creatorPreview)
	}
	preview, err := repo.WorkItems.PreviewRecordBatchUpdate(ctx, workItemActor(lead), project.ID, workitemfixture.RecordBatchUpdateInput{
		ExpectedConfigRevision: config.Revision, AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Set: []string{head.MemberID}},
		Items: []workitemmodel.RecordBatchUpdateItem{{ID: assigned.ID, Revision: currentWorkItemRevision(t, repo, lead, project.ID, assigned.ID)}},
	})
	must(t, err)
	if preview.CanApply || len(preview.Items) != 1 || preview.Items[0].Code != "record_visibility_rule_forbidden" {
		t.Fatalf("batch preview did not evaluate the proposed assignee change: %+v", preview)
	}
	_, err = repo.WorkItems.UpdateRecord(ctx, workItemActor(lead), project.ID, assigned.ID, workitemtx.UpdateRecordTxInput{
		Revision: assigned.Revision, AssigneeIDs: []string{head.MemberID},
	})
	requireDomainError(t, err, http.StatusForbidden, "record_visibility_rule_forbidden")
	if item := assertRead(lead, assigned, true); item.Revision != assigned.Revision || !slices.Equal(item.AssigneeIDs, []string{worker.MemberID}) {
		t.Fatalf("failed reassignment changed the work item: %+v", item)
	}

	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(owner), owner.RequestID, lead.MemberID, false)
	must(t, err)
	assertRead(head, reviewed, false)
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(owner), owner.RequestID, lead.MemberID, true)
	must(t, err)
	assertRead(head, reviewed, true)

	transferred := slices.Clone(lines)
	transferred[0].ManagerID = replacement.MemberID
	input := identityfixture.OrganizationDirectoryInput{Revision: directory.Revision, Departments: departments, ReportingLines: &transferred}
	projectLock, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer projectLock.Rollback()
	_, err = projectLock.ExecContext(ctx, `SELECT id FROM projects WHERE (tenant_id, id) = ($1, $2) FOR UPDATE`, owner.TenantID, project.ID)
	must(t, err)
	blocked, cancel := context.WithTimeout(ctx, 180*time.Millisecond)
	_, err = repo.Identity.ReplaceOrganizationDirectory(blocked, testSubject(owner), owner.RequestID, input)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("reporting change committed or did not wait for an in-flight project write: %v", err)
	}
	blocked, cancel = context.WithTimeout(ctx, 180*time.Millisecond)
	_, err = repo.Identity.SetTenantMemberActive(blocked, testSubject(owner), owner.RequestID, replacement.MemberID, false)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a reporting member's deactivation bypassed the in-flight project write: %v", err)
	}
	must(t, projectLock.Rollback())
	directory, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, input)
	must(t, err)
	assertRead(lead, assigned, false)
	assertRead(lead, reviewed, false)
	assertRead(lead, followUp, false)
	assertRead(head, reviewed, true)
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(owner), owner.RequestID, replacement.MemberID, false)
	must(t, err)
	assertRead(head, reviewed, false)
	_, err = repo.Identity.SetTenantMemberActive(ctx, testSubject(owner), owner.RequestID, replacement.MemberID, true)
	must(t, err)
	assertRead(head, reviewed, true)
	_, err = repo.WorkItems.Record(ctx, workItemActor(replacement), project.ID, assigned.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, replacement.MemberID, "viewer")
	must(t, err)
	if item := assertRead(replacement, assigned, true); len(item.Values["memo"]) != 0 {
		t.Fatal("dynamic row visibility bypassed field permissions")
	}
	page, err := repo.WorkItemQuery.QueryRecords(ctx, workItemQueryCaller(lead), project.ID, workitemqueryfixture.RecordQueryInput{})
	must(t, err)
	if slices.ContainsFunc(page.Items, func(item workitemqueryfixture.RecordQueryItem) bool {
		return item.ID == assigned.ID || item.ID == reviewed.ID
	}) {
		t.Fatal("query retained the transferred employee's work items at the old manager")
	}
	_, err = repo.WorkItems.RecordHistory(ctx, workItemActor(lead), project.ID, assigned.ID, workitemmodel.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	result, err := repo.WorkItemQuery.ExportRecords(ctx, workItemQueryCaller(lead), project.ID, workitemqueryfixture.RecordExportInput{RecordIDs: []string{assigned.ID}, OmitUnavailable: true})
	must(t, err)
	if result.Count != 0 {
		t.Fatal("export retained the transferred employee's work item at the old manager")
	}
	directory, err = repo.Identity.ReplaceOrganizationDirectory(ctx, testSubject(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{
		Revision: directory.Revision, Departments: departments, ReportingLines: &noLines,
	})
	must(t, err)
	if directory.Revision != 3 || directory.ReportingLines == nil || len(directory.ReportingLines) != 0 {
		t.Fatalf("explicitly clearing the graph had an unexpected result: %+v", directory)
	}
	assertRead(replacement, assigned, false)
	var auditRows int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_organization_directory_events
		WHERE tenant_id = $1 AND jsonb_typeof(snapshot->'reportingLines') = 'array'`, owner.TenantID).Scan(&auditRows))
	if auditRows != 3 {
		t.Fatalf("expected first, transfer, clear reporting graph revisions in directory audit, got %d", auditRows)
	}
}
