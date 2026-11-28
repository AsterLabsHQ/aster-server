package store_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseSpaceAuthoredProjectTemplate(t *testing.T, db *sql.DB, repo *store.Store, owner, member, foreign store.Principal) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.CreateSpace(ctx, owner, "先定义模板的空间")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, space.ID, member.MemberID, "member")
	must(t, err)
	config, err := repo.SpaceDraft(ctx, owner, space.ID)
	must(t, err)
	if len(config.Types) != 0 || len(config.Fields) != 0 || len(config.Relations) != 0 {
		t.Fatalf("new space unexpectedly contains business configuration: %+v", config)
	}
	definitions := sampleSpaceConfiguration()
	definitions.Revision = config.Revision
	definitions.Types = append(definitions.Types, store.SpaceType{ID: "repair-task", Key: "repair-task", Name: "修复工序", IsTask: true})
	base1 := publishAccessPolicyRelease(t, repo, owner, space.ID, definitions)
	input := store.CreateTemplateInput{
		Name: "缺陷处理模板", SpaceID: space.ID, SpaceReleaseRevision: base1.Revision, DraftOnly: true,
	}
	_, err = repo.CreateTemplate(ctx, member, input)
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.CreateTemplate(ctx, foreign, input)
	requireSpaceError(t, err, http.StatusNotFound, "space_not_found")
	invalidSource := input
	invalidSource.ProjectID = "legacy-project"
	_, err = repo.CreateTemplate(ctx, owner, invalidSource)
	requireSpaceError(t, err, http.StatusBadRequest, "invalid_template_source")
	invalidSource = input
	invalidSource.SpaceReleaseRevision = 0
	_, err = repo.CreateTemplate(ctx, owner, invalidSource)
	requireSpaceError(t, err, http.StatusBadRequest, "invalid_template_source")
	invalidSource.SpaceReleaseRevision = 999
	_, err = repo.CreateTemplate(ctx, owner, invalidSource)
	requireSpaceError(t, err, http.StatusNotFound, "space_release_not_found")

	template, err := repo.CreateTemplate(ctx, owner, input)
	must(t, err)
	draft, err := repo.TemplateDraft(ctx, owner, template.ID)
	must(t, err)
	if template.Revision != 0 || draft.DraftRevision != 1 || draft.ProjectID != "" || !draft.SpaceAuthored ||
		draft.SpaceReleaseRevision != base1.Revision || draft.SpaceConfiguration == nil ||
		!reflect.DeepEqual(draft.SpaceConfiguration.Types, base1.Configuration.Types) {
		t.Fatalf("independent draft failed to pin the space definition: template=%+v draft=%+v", template, draft)
	}
	drafts, err := repo.TemplateDrafts(ctx, owner)
	must(t, err)
	if !slices.ContainsFunc(drafts, func(item store.ProjectTemplateDraftSummary) bool {
		return item.ID == template.ID && item.SpaceAuthored
	}) {
		t.Fatal("draft catalog omitted its source mode")
	}
	_, err = repo.TemplateDraft(ctx, member, template.ID)
	requireSpaceError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.TemplateRelease(ctx, owner, template.ID, 1)
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")

	modules := []store.Module{{ID: "bugs", TypeID: "bug", Name: "缺陷列表", DefaultViewID: "bug-view"}}
	views := []store.ProjectTemplateSharedView{{
		SourceID:  "bug-view",
		ViewInput: store.ViewInput{Name: "待修复", TypeID: "bug", Mode: "list", Visibility: "shared", StatusID: "open"},
	}}
	tasks := []store.TaskTemplate{{
		ID: "repair-pack", Name: "修复与验证", ParentTypeID: "bug", DefaultOnCreate: true,
		Items: []store.TaskTemplateItem{
			{ID: "fix", TypeID: "repair-task", Title: "修复", AssigneeRoleID: "developer"},
			{ID: "check", TypeID: "repair-task", Title: "验证", AssigneeRoleID: "qa", DependsOn: []string{"fix"}},
		},
	}}
	edits := store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: draft.Name, Modules: &modules, TaskTemplates: &tasks, SharedViews: &views,
	}
	projectRecapture := edits
	projectRecapture.ProjectID = "legacy-project"
	_, err = repo.SaveTemplateDraft(ctx, owner, template.ID, projectRecapture)
	requireSpaceError(t, err, http.StatusBadRequest, "template_source_scope_mismatch")
	draft, err = repo.SaveTemplateDraft(ctx, owner, template.ID, edits)
	must(t, err)
	_, err = repo.PublishTemplateDraft(ctx, owner, template.ID, edits.DraftRevision)
	requireSpaceError(t, err, http.StatusConflict, "stale_template_draft")
	first, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	if first.Revision != 1 || first.SpaceReleaseRevision != base1.Revision ||
		!reflect.DeepEqual(first.Configuration.Modules, modules) ||
		!reflect.DeepEqual(first.SharedViews, views) || len(first.Configuration.TaskTemplates) != 1 {
		t.Fatalf("first template publication did not preserve authoring sections: %+v", first)
	}
	memberPreview, err := repo.TemplateRelease(ctx, member, template.ID, first.Revision)
	must(t, err)
	if len(memberPreview.Configuration.Modules) != 1 || len(memberPreview.Configuration.TaskTemplates) != 1 {
		t.Fatalf("member cannot preview the released nonrestricted template: %+v", memberPreview)
	}
	_, err = repo.TemplateRelease(ctx, foreign, template.ID, first.Revision)
	requireSpaceError(t, err, http.StatusNotFound, "template_not_found")

	definitions, err = repo.SpaceDraft(ctx, owner, space.ID)
	must(t, err)
	definitions.Types[0].Name = "问题单"
	base2 := publishAccessPolicyRelease(t, repo, owner, space.ID, definitions)
	modules[0].Name = "问题单视图"
	rebase := store.SaveProjectTemplateDraftInput{
		DraftRevision: draft.DraftRevision, Name: "问题处理模板", SpaceReleaseRevision: &base2.Revision, Modules: &modules,
	}
	invalidRevision := int64(999)
	invalidRebase := rebase
	invalidRebase.SpaceReleaseRevision = &invalidRevision
	_, err = repo.SaveTemplateDraft(ctx, owner, template.ID, invalidRebase)
	requireSpaceError(t, err, http.StatusNotFound, "space_release_not_found")
	rebased, err := repo.SaveTemplateDraft(ctx, owner, template.ID, rebase)
	must(t, err)
	if rebased.ProjectID != "" || rebased.SpaceReleaseRevision != base2.Revision ||
		len(rebased.SharedViews) != 1 || len(rebased.Configuration.TaskTemplates) != 1 {
		t.Fatalf("draft rebase dropped independent authoring sections: %+v", rebased)
	}
	second, err := repo.PublishTemplateDraft(ctx, owner, template.ID, rebased.DraftRevision)
	must(t, err)
	if second.Revision != 2 || second.SpaceReleaseRevision != base2.Revision || second.Configuration.Modules[0].Name != "问题单视图" {
		t.Fatalf("template v2 does not carry the rebased definitions: %+v", second)
	}
	replay, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	if !reflect.DeepEqual(replay, first) {
		t.Fatalf("replaying v1 publication after v2 changed its durable result: %+v", replay)
	}
	directInput := input
	directInput.Name = "直接发布模板"
	directInput.DraftOnly = false
	direct, err := repo.CreateTemplate(ctx, owner, directInput)
	must(t, err)
	if direct.Revision != 1 || direct.SpaceReleaseRevision != base1.Revision {
		t.Fatalf("direct publication did not retain the supplied space version: %+v", direct)
	}
	assertAuthoredTemplateAudit(t, db, owner, space, first, second, direct)
	assertAuthoredTemplateProjects(t, repo, owner, member, space, first, second)
}

func assertAuthoredTemplateAudit(t *testing.T, db *sql.DB, owner store.Principal, space store.Space, first, second store.ProjectTemplateRelease, direct store.Template) {
	t.Helper()
	ctx := t.Context()
	var projects, sourcedDrafts, audit, outbox, linkedEvents int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM projects WHERE tenant_id=$1 AND space_id=$2),
		(SELECT count(*) FROM project_template_drafts WHERE tenant_id=$1 AND space_id=$2 AND source_project_id IS NOT NULL),
		(SELECT count(*) FROM space_config_audit_events WHERE tenant_id=$1 AND space_id=$2 AND event_type='space.project_template_published'),
		(SELECT count(*) FROM space_config_outbox WHERE tenant_id=$1 AND space_id=$2 AND event_type='space.project_template_published'),
		(SELECT count(*) FROM space_config_outbox o JOIN space_config_audit_events a ON (a.tenant_id,a.space_id,a.id)=(o.tenant_id,o.space_id,o.event_id)
		 WHERE o.tenant_id=$1 AND o.space_id=$2 AND o.event_type='space.project_template_published'
		 AND a.release_revision IS NULL AND a.actor_member_id=$3 AND a.request_id=$4
		 AND a.details=o.payload->'data' AND o.payload #>> '{resource,type}'='project_template'
		 AND o.payload #>> '{resource,id}'=a.details->>'templateId')`,
		owner.TenantID, space.ID, owner.MemberID, owner.RequestID).Scan(&projects, &sourcedDrafts, &audit, &outbox, &linkedEvents))
	if projects != 0 || sourcedDrafts != 0 || audit != 3 || outbox != audit || linkedEvents != audit {
		t.Fatalf("publication fabricated a project or lost/duplicated the scoped audit: projects=%d source=%d audit=%d outbox=%d linked=%d",
			projects, sourcedDrafts, audit, outbox, linkedEvents)
	}
	for _, expected := range []struct {
		id                    string
		base, revision, draft int64
	}{{first.ID, first.SpaceReleaseRevision, first.Revision, first.DraftRevision},
		{second.ID, second.SpaceReleaseRevision, second.Revision, second.DraftRevision},
		{direct.ID, direct.SpaceReleaseRevision, direct.Revision, 1}} {
		var count int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_config_outbox
			WHERE tenant_id=$1 AND space_id=$2 AND event_type='space.project_template_published'
			AND payload #>> '{data,templateId}'=$3 AND (payload #>> '{data,spaceReleaseRevision}')::bigint=$4
			AND (payload #>> '{data,templateRevision}')::bigint=$5 AND (payload #>> '{data,draftRevision}')::bigint=$6`,
			owner.TenantID, space.ID, expected.id, expected.base, expected.revision, expected.draft).Scan(&count))
		if count != 1 {
			t.Fatalf("missing or duplicate publication lineage for %+v: %d", expected, count)
		}
	}
}

func assertAuthoredTemplateProjects(t *testing.T, repo *store.Store, owner, member store.Principal, space store.Space, first, second store.ProjectTemplateRelease) {
	t.Helper()
	ctx := t.Context()
	var projectIDs, viewIDs []string
	for i, release := range []store.ProjectTemplateRelease{first, second} {
		project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
			Name: release.Name, SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
		})
		must(t, err)
		workspace, err := repo.Workspace(ctx, owner, project.ID)
		must(t, err)
		views, err := repo.Views(ctx, owner, project.ID)
		must(t, err)
		if project.TemplateRevision != release.Revision || len(workspace.Records) != 0 ||
			len(workspace.Members) != 1 || workspace.SpaceRelease == nil || workspace.SpaceRelease.Revision != release.SpaceReleaseRevision ||
			workspace.Types[0].Name != []string{"缺陷", "问题单"}[i] || len(workspace.Relations) != 1 ||
			len(workspace.Modules) != 1 || workspace.Modules[0].Name != release.Configuration.Modules[0].Name ||
			len(views) != 1 || workspace.Modules[0].DefaultViewID != views[0].ID || views[0].ID == "bug-view" {
			t.Fatalf("template v%d failed pinned, isolated instantiation: project=%+v workspace=%+v views=%+v", release.Revision, project, workspace, views)
		}
		projectIDs, viewIDs = append(projectIDs, project.ID), append(viewIDs, views[0].ID)
	}
	if projectIDs[0] == projectIDs[1] || viewIDs[0] == viewIDs[1] {
		t.Fatalf("instantiated projects share identity: projects=%v views=%v", projectIDs, viewIDs)
	}
	projectID := projectIDs[0]
	_, err := repo.SetProjectMember(ctx, owner, projectID, member.MemberID, "editor")
	must(t, err)
	parent, err := repo.CreateRecord(ctx, owner, projectID, store.CreateRecordInput{
		TypeID: "bug", Title: "可实例化工序", WorkflowID: "hotfix",
		RoleAssignments: map[string][]string{"developer": {owner.MemberID, member.MemberID}, "qa": {member.MemberID}},
	}, "")
	must(t, err)
	ids := requireCreatedTaskPack(t, parent, "repair-pack", 2)
	build, err := repo.Record(ctx, owner, projectID, ids[0])
	must(t, err)
	check, err := repo.Record(ctx, owner, projectID, ids[1])
	must(t, err)
	if build.OwnerID != parent.ID || len(build.AssigneeIDs) != 2 || check.OwnerID != parent.ID ||
		!slices.Equal(check.AssigneeIDs, []string{member.MemberID}) || !slices.Equal(check.PredecessorIDs, []string{build.ID}) ||
		parent.WorkflowID != "hotfix" || parent.SpaceReleaseRevision != first.SpaceReleaseRevision ||
		string(parent.Values["priority"]) != `"urgent"` {
		t.Fatalf("instantiation lost workflow/default/roles/dependencies: parent=%+v build=%+v check=%+v", parent, build, check)
	}
	req, err := repo.CreateRecord(ctx, owner, projectID, store.CreateRecordInput{
		TypeID: "requirement", Title: "紧急需求",
		Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)},
	}, "")
	must(t, err)
	_, err = repo.CreateLink(ctx, owner, projectID, store.CreateLinkInput{
		RelationID: "issue_requirement", SourceID: parent.ID, TargetID: req.ID,
	})
	must(t, err)
	closed := "closed"
	updated, err := repo.UpdateRecord(ctx, member, projectID, parent.ID, store.UpdateRecordInput{
		Revision: parent.Revision, Status: &closed,
		TransitionValues: map[string]json.RawMessage{"evidence": json.RawMessage(`"自动测试通过"`)},
	})
	must(t, err)
	if updated.Status != closed {
		t.Fatalf("inherited transition did not use its role and form: %+v", updated)
	}
}
