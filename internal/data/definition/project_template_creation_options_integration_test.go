package definition_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func exerciseProjectTemplateParts(t *testing.T, db *sql.DB, repo *projectfixture.World, owner, editor testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(owner), "选择式模板复用")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{ID: "task", Key: "task", Name: "处理任务", IsTask: true})
	release := publishDefinitionTemplate(t, repo, owner, space.ID, draft)
	source, err := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "部分复用来源", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), source.ID, editor.MemberID, "editor")
	must(t, err)
	view, err := repo.Views.CreateView(ctx, viewActor(owner), source.ID, configmodel.ViewInput{Name: "可复用缺陷", Mode: "list", TypeID: "bug", Visibility: "shared"})
	must(t, err)
	_, err = repo.Views.CreateView(ctx, viewActor(owner), source.ID, configmodel.ViewInput{Name: "仅个人使用", Mode: "list", TypeID: "bug", Visibility: "private"})
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForTest(owner), source.ID)
	must(t, err)
	config.Modules = []configmodel.Module{{ID: "bugs", TypeID: "bug", Name: "缺陷复核", DefaultViewID: view.ID}}
	config.TaskTemplates = []configmodel.TaskTemplate{{ID: "review-pack", Name: "复核流程包", ParentTypeID: "bug", Items: []configmodel.TaskTemplateItem{
		{ID: "check", TypeID: "task", Title: "复核"},
	}}}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForTest(owner), source.ID, projectContent(config))
	must(t, err)
	sourceConfig, err := repo.Definition.Config(ctx, definitionActorForTest(owner), source.ID)
	must(t, err)
	bug, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "来源缺陷",
		AssigneeIDs: []string{editor.MemberID}, RoleAssignments: map[string][]string{"qa": {editor.MemberID}}}, "")
	must(t, err)
	requirement, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), source.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "来源需求",
		Values: map[string]json.RawMessage{"priority": json.RawMessage(`"urgent"`)}}, "")
	must(t, err)
	_, err = repo.WorkItems.CreateLink(ctx, workItemActor(owner), source.ID, workitemmodel.CreateLinkInput{RelationID: "issue_requirement", SourceID: bug.ID, TargetID: requirement.ID})
	must(t, err)
	template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForTest(owner), configmodel.CreateTemplateInput{ProjectID: source.ID, Name: "选择式模板"})
	must(t, err)
	create := func(input configmodel.CreateProjectInput) definitionmodel.Project {
		t.Helper()
		project, err := createDefinitionProject(ctx, repo, owner, input)
		must(t, err)
		return project
	}
	assertParts := func(project definitionmodel.Project, modules, packs, views bool) {
		t.Helper()
		config, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
		must(t, err)
		if project.TemplateID != template.ID || project.TemplateRevision != template.Revision ||
			!reflect.DeepEqual(config.Types, sourceConfig.Types) || !reflect.DeepEqual(config.Relations, sourceConfig.Relations) {
			t.Fatalf("template parts changed adopted schema or provenance: %+v / %+v", project, config)
		}
		projectRecords, err := repo.ProjectRecords(ctx, workItemActor(owner), project.ID)
		must(t, err)
		projectMembers, err := repo.Definition.ProjectMembers(ctx, definitionActorForTest(owner), project.ID)
		must(t, err)
		if len(projectRecords) != 0 ||
			len(projectMembers) != 1 || projectMembers[0].ID != owner.MemberID {
			t.Fatalf("template cloned business state: records=%+v members=%+v", projectRecords, projectMembers)
		}
		savedViews, err := readTemplateViews(ctx, repo, testSubject(owner), project.ID)
		must(t, err)
		if (len(config.Modules) == 1) != modules || (len(config.TaskTemplates) == 1) != packs || (len(savedViews) == 1) != views ||
			len(config.Modules) > 1 || len(config.TaskTemplates) > 1 || len(savedViews) > 1 {
			t.Fatalf("unexpected portable sections: modules=%+v tasks=%+v views=%+v", config.Modules, config.TaskTemplates, savedViews)
		}
		if packs && !reflect.DeepEqual(config.TaskTemplates, sourceConfig.TaskTemplates) {
			t.Fatalf("task template snapshot changed: %+v", config.TaskTemplates)
		}
		if views && (savedViews[0].ID == view.ID || savedViews[0].Name != view.Name || savedViews[0].Visibility != "shared") {
			t.Fatalf("portable view should be recreated and private view omitted: %+v", savedViews)
		}
		if modules {
			wantedView := ""
			if views {
				wantedView = savedViews[0].ID
			}
			if config.Modules[0].DefaultViewID != wantedView || config.Modules[0].Name != "缺陷复核" {
				t.Fatalf("module did not clear or remap its default view: %+v", config.Modules[0])
			}
		}
	}
	request := configmodel.CreateProjectInput{Name: "模板全部部分", SpaceID: space.ID, TemplateID: template.ID, IdempotencyKey: "template-parts-all"}
	all := create(request)
	assertParts(all, true, true, true)
	full := []string{"taskTemplates", "modules", "sharedViews", "automationTemplates"}
	request.TemplateParts = &full
	if replay := create(request); replay != all {
		t.Fatalf("explicit full selection failed to replay omission: %+v", replay)
	}
	var createdWithFullParts int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id=$1 AND project_id=$2 AND event_type='project.created'
		AND NOT ((payload->'data') ? 'templateParts')`, owner.TenantID, all.ID).Scan(&createdWithFullParts))
	if createdWithFullParts != 1 {
		t.Fatalf("full replay duplicated the event or changed canonical provenance: %d", createdWithFullParts)
	}
	for _, tc := range []struct {
		name                  string
		parts                 []string
		modules, packs, views bool
	}{
		{"仅空间定义", []string{}, false, false, false},
		{"仅模块", []string{"modules"}, true, false, false},
		{"仅任务模板", []string{"taskTemplates"}, false, true, false},
		{"仅共享视图", []string{"sharedViews"}, false, false, true},
	} {
		project := create(configmodel.CreateProjectInput{Name: tc.name, SpaceID: space.ID, TemplateID: template.ID, TemplateParts: &tc.parts})
		assertParts(project, tc.modules, tc.packs, tc.views)
		if len(tc.parts) == 0 {
			var value string
			must(t, db.QueryRowContext(ctx, `SELECT (payload #> '{data,templateParts}')::text FROM event_outbox
				WHERE tenant_id=$1 AND project_id=$2 AND event_type='project.created'`, owner.TenantID, project.ID).Scan(&value))
			if value != "[]" {
				t.Fatalf("empty selection was not recorded explicitly: %q", value)
			}
			item, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "用固定定义新建", WorkflowID: "hotfix"}, "")
			must(t, err)
			if item.WorkflowID != "hotfix" || string(item.Values["priority"]) != `"urgent"` {
				t.Fatalf("explicit empty selection did not retain the pinned fields and workflows: %+v", item)
			}
		}
	}
	subset := []string{"taskTemplates", "modules"}
	request = configmodel.CreateProjectInput{Name: "模板顺序幂等", SpaceID: space.ID, TemplateID: template.ID,
		TemplateParts: &subset, IdempotencyKey: "template-parts-subset"}
	partial := create(request)
	assertParts(partial, true, true, false)
	reordered := []string{"modules", "taskTemplates"}
	request.TemplateParts = &reordered
	if replay := create(request); replay != partial {
		t.Fatalf("reordered template parts failed to replay: %+v", replay)
	}
	changed := []string{"modules"}
	request.TemplateParts = &changed
	_, err = createDefinitionProject(ctx, repo, owner, request)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	for _, parts := range [][]string{{"modules", "modules"}, {"records"}} {
		_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "无效模板部分", TemplateID: template.ID, SpaceID: space.ID, TemplateParts: &parts})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_template_parts")
	}
	emptyParts := []string{}
	_, err = createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{Name: "无模板不能选部分", TemplateParts: &emptyParts})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_template_parts")
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "定制模板无样本", SpaceID: space.ID, TemplateID: template.ID, IncludeSampleData: true})
	requireDomainError(t, err, http.StatusBadRequest, "sample_data_unavailable")
	_, err = repo.Definition.CreateProject(ctx, definitionActorForTest(owner), configmodel.CreateProjectInput{Name: "项目定义无样本数据", SpaceID: space.ID, IncludeSampleData: true, TemplateID: release.ID, TemplateRevision: release.Revision})
	requireDomainError(t, err, http.StatusBadRequest, "sample_data_unavailable")
}

func exerciseProjectSampleData(t *testing.T, db *sql.DB, repo *projectfixture.World, owner testworld.Actor) {
	t.Helper()
	ctx := t.Context()
	create := func(input configmodel.CreateProjectInput) definitionmodel.Project {
		t.Helper()
		project, err := createDefinitionProject(ctx, repo, owner, input)
		must(t, err)
		return project
	}
	for _, templateID := range []string{"", "blank", "software", "content"} {
		project := create(configmodel.CreateProjectInput{Name: "不自动写入样本 " + templateID, TemplateID: templateID})
		workspace, err := repo.WorkItems.Workspace(ctx, workItemActor(owner), project.ID)
		must(t, err)
		items, err := repo.ProjectRecords(ctx, workItemActor(owner), project.ID)
		must(t, err)
		members, err := repo.Definition.ProjectMembers(ctx, definitionActorForTest(owner), project.ID)
		must(t, err)
		if len(items) != 0 || len(members) != 1 || members[0].ID != owner.MemberID {
			t.Fatalf("omitting sample data populated project for %q: records=%+v members=%+v", templateID, items, members)
		}
		if templateID == "" {
			continue
		}
		versions, err := repo.Definition.TemplateReleases(ctx, definitionActorForTest(owner), templateID)
		must(t, err)
		preview, err := repo.Definition.TemplateRelease(ctx, definitionActorForTest(owner), templateID, 1)
		must(t, err)
		if len(versions) != 1 || versions[0] != preview.Template || preview.Revision != 1 ||
			preview.SampleDataAvailable != (templateID != "blank") || len(preview.Configuration.Types) != len(workspace.Types) ||
			!reflect.DeepEqual(preview.Configuration.Modules, workspace.Modules) || !preview.PublishedAt.IsZero() {
			t.Fatalf("built-in preview did not match instantiated configuration for %q: %+v", templateID, preview)
		}
	}
	for _, templateID := range []string{"", "blank", "unknown-template"} {
		_, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{Name: "不能添加示例", TemplateID: templateID, IncludeSampleData: true})
		requireDomainError(t, err, http.StatusBadRequest, "sample_data_unavailable")
	}
	for _, tc := range []struct {
		template      string
		ownerType     string
		relationTypes map[string][2]string
		omitParts     bool
	}{
		{"software", "requirement", map[string][2]string{"iteration_requirement": {"iteration", "requirement"}, "requirement_bug": {"requirement", "bug"}}, false},
		{"content", "shot", map[string][2]string{"cast": {"shot", "asset"}, "props": {"shot", "asset"}}, true},
	} {
		t.Run(tc.template, func(t *testing.T) {
			input := configmodel.CreateProjectInput{Name: "包含示例的项目 " + tc.template, TemplateID: tc.template,
				IncludeSampleData: true, IdempotencyKey: "samples-" + tc.template}
			if tc.omitParts {
				parts := []string{}
				input.TemplateParts = &parts
			}
			project := create(input)
			if replay := create(input); replay != project {
				t.Fatalf("sample replay changed project identity: %+v", replay)
			}
			input.IncludeSampleData = false
			_, err := createDefinitionProject(ctx, repo, owner, input)
			requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
			items, err := repo.ProjectRecords(ctx, workItemActor(owner), project.ID)
			must(t, err)
			links, err := repo.ProjectLinks(ctx, workItemActor(owner), project.ID, items)
			must(t, err)
			members, err := repo.Definition.ProjectMembers(ctx, definitionActorForTest(owner), project.ID)
			must(t, err)
			if len(members) != 1 || members[0].ID != owner.MemberID || len(items) < 5 || len(links) < 2 {
				t.Fatalf("sample project did not create a useful isolated dataset: records=%d links=%d members=%+v", len(items), len(links), members)
			}
			records := make(map[string]workitemmodel.Record, len(items))
			for _, item := range items {
				record, err := repo.WorkItems.Record(ctx, workItemActor(owner), project.ID, item.ID)
				must(t, err)
				records[record.ID] = record
				if len(record.AssigneeIDs) != 0 || len(record.RoleAssignments) != 0 {
					t.Fatalf("sample copied identity assignments: %+v", record)
				}
			}
			ownedTasks := 0
			for _, record := range records {
				if record.TypeID == "task" && records[record.OwnerID].TypeID == tc.ownerType {
					ownedTasks++
				}
			}
			if ownedTasks < 2 {
				t.Fatalf("sample tasks lack a work item owner of type %s: %+v", tc.ownerType, records)
			}
			foundRelations := make(map[string]bool)
			for _, link := range links {
				types, known := tc.relationTypes[link.RelationID]
				if known && records[link.SourceID].TypeID == types[0] && records[link.TargetID].TypeID == types[1] {
					foundRelations[link.RelationID] = true
				}
			}
			if len(foundRelations) != len(tc.relationTypes) {
				t.Fatalf("sample relations did not join expected records: %+v", links)
			}
			if tc.omitParts {
				config, err := repo.Definition.Config(ctx, definitionActorForTest(owner), project.ID)
				must(t, err)
				if len(config.Modules) != 0 || len(config.TaskTemplates) != 0 {
					t.Fatalf("samples implicitly retained unselected template parts: %+v", config)
				}
			}
			var projectEvents, createdOutbox, linkedOutbox, createdAudit, linkedAudit int
			var beforeSamples bool
			must(t, db.QueryRowContext(ctx, `SELECT
				count(*) FILTER (WHERE event_type='project.created' AND payload #> '{data,includeSampleData}'='true'::jsonb),
				count(*) FILTER (WHERE event_type='work_item.created'),
				count(*) FILTER (WHERE event_type='work_item.linked'),
				COALESCE(min(position) FILTER (WHERE event_type='project.created') < min(position) FILTER (WHERE event_type='work_item.created'), false)
				FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)`, owner.TenantID, project.ID).
				Scan(&projectEvents, &createdOutbox, &linkedOutbox, &beforeSamples))
			must(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE event_type='work_item.created'),
				count(*) FILTER (WHERE event_type='work_item.linked') FROM audit_events WHERE (tenant_id,project_id)=($1,$2)`,
				owner.TenantID, project.ID).Scan(&createdAudit, &linkedAudit))
			if projectEvents != 1 || !beforeSamples || createdOutbox != len(items) || createdAudit != createdOutbox ||
				linkedOutbox != len(links) || linkedAudit != linkedOutbox {
				t.Fatalf("sample events were duplicated, unordered or missing: project=%d ordered=%v records=%d/%d links=%d/%d",
					projectEvents, beforeSamples, createdOutbox, createdAudit, linkedOutbox, linkedAudit)
			}
		})
	}
	countEffects := func() [8]int {
		t.Helper()
		var result [8]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM spaces WHERE tenant_id=$1), (SELECT count(*) FROM projects WHERE tenant_id=$1),
			(SELECT count(*) FROM project_config_revisions WHERE tenant_id=$1), (SELECT count(*) FROM records WHERE tenant_id=$1),
			(SELECT count(*) FROM record_links WHERE tenant_id=$1), (SELECT count(*) FROM audit_events WHERE tenant_id=$1),
			(SELECT count(*) FROM event_outbox WHERE tenant_id=$1), (SELECT count(*) FROM project_creation_idempotency WHERE tenant_id=$1)`,
			owner.TenantID).Scan(&result[0], &result[1], &result[2], &result[3], &result[4], &result[5], &result[6], &result[7]))
		return result
	}
	input, err := inProjectSpace(ctx, repo, owner, configmodel.CreateProjectInput{Name: "写入示例失败后重试", TemplateID: "software", IncludeSampleData: true, IdempotencyKey: "sample-rollback"})
	must(t, err)
	beforeFailure := countEffects()
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT test_reject_sample_link
		CHECK (event_type <> 'work_item.linked') NOT VALID`)
	must(t, err)
	_, failed := repo.Definition.CreateProject(ctx, definitionActorForTest(owner), input)
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT test_reject_sample_link`)
	must(t, err)
	var pgError *pgconn.PgError
	if !errors.As(failed, &pgError) || pgError.ConstraintName != "test_reject_sample_link" {
		t.Fatalf("expected seed link failure after the project existed in the transaction: %v", failed)
	}
	if afterFailure := countEffects(); afterFailure != beforeFailure {
		t.Fatalf("failed seed left partial database effects: %v / %v", beforeFailure, afterFailure)
	}
	recovered := create(input)
	if replay := create(input); replay != recovered {
		t.Fatalf("recovered sample project did not replay: %+v / %+v", recovered, replay)
	}
	recoveredItems, err := repo.ProjectRecords(ctx, workItemActor(owner), recovered.ID)
	must(t, err)
	recoveredLinks, err := repo.ProjectLinks(ctx, workItemActor(owner), recovered.ID, recoveredItems)
	must(t, err)
	if len(recoveredItems) == 0 || len(recoveredLinks) == 0 {
		t.Fatalf("retry after sample rollback did not reseed: records=%+v links=%+v", recoveredItems, recoveredLinks)
	}
}
