package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
)

func exerciseProjectSpaceDraftImport(t *testing.T, ctx context.Context, db *sql.DB, repo *store.Store, actor store.Principal) {
	t.Helper()
	project, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "既有交付项目"})
	must(t, err)
	other, err := repo.CreateSpace(ctx, actor, "另一空间")
	must(t, err)
	priority := store.Field{ID: "priority-id", Key: "priority", Name: "优先级", Kind: "select", Required: true,
		Options: []store.Option{{ID: "high", Label: "高"}, {ID: "normal", Label: "正常"}}}
	optionalPriority := priority
	optionalPriority.Required = false
	projectConfig, err := repo.Config(ctx, actor, project.ID)
	must(t, err)
	projectConfig.Types = []store.Type{
		{ID: "delivery", Key: "delivery", Name: "交付", Fields: []store.Field{priority}, Workflow: &store.Workflow{
			InitialStatusID: "queued", Statuses: []store.WorkflowStatus{{ID: "queued", Name: "等待", Category: "todo"}, {ID: "sent", Name: "已交付", Category: "done"}},
			Transitions: []store.WorkflowTransition{{From: "queued", To: "sent"}},
		}},
		{ID: "check", Key: "check", Name: "验证任务", IsTask: true, Fields: []store.Field{optionalPriority, {ID: "note", Key: "note", Name: "验证说明", Kind: "text"}}},
	}
	projectConfig.Modules = []store.Module{{ID: "delivery-dashboard", TypeID: "delivery", Name: "全部交付"}}
	limit := 3
	projectConfig.Relations = []store.Relation{{ID: "verify", Name: "验证", ReverseName: "验证对象", SourceTypeID: "check", TargetTypeID: "delivery",
		TargetFieldID: priority.ID, TargetOptionID: "high", SourceMax: &limit}}
	projectConfig, err = repo.PublishConfig(ctx, actor, project.ID, projectConfig)
	must(t, err)
	_, err = repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "现有交付",
		Values: map[string]json.RawMessage{priority.ID: json.RawMessage(`"high"`)}}, "")
	must(t, err)

	reader := store.Principal{TenantID: actor.TenantID, MemberID: "reader"}
	_, err = repo.SetProjectMember(ctx, actor, project.ID, reader.MemberID, "editor")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, actor, project.SpaceID, reader.MemberID, "admin")
	must(t, err)
	_, err = repo.ImportProjectSpaceDraft(ctx, reader, project.SpaceID, project.ID, 1)
	requireDomainError(t, err, http.StatusForbidden, "project_admin_required")
	_, err = repo.SetProjectMember(ctx, actor, project.ID, reader.MemberID, "admin")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, actor, project.SpaceID, reader.MemberID, "member")
	must(t, err)
	_, err = repo.ImportProjectSpaceDraft(ctx, reader, project.SpaceID, project.ID, 1)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.ImportProjectSpaceDraft(ctx, actor, other.ID, project.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "project_not_in_space")
	foreign := store.Principal{TenantID: "other-config-tenant", MemberID: actor.MemberID}
	_, err = repo.ImportProjectSpaceDraft(ctx, foreign, project.SpaceID, project.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	before, err := repo.Workspace(ctx, actor, project.ID)
	must(t, err)
	var eventCountBefore int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2`, actor.TenantID, project.ID).Scan(&eventCountBefore))
	draft, err := repo.ImportProjectSpaceDraft(ctx, actor, project.SpaceID, project.ID, 1)
	must(t, err)
	if draft.Revision != 2 || len(draft.Types) != 2 || len(draft.Fields) != 2 || len(draft.Workflows) != 2 || len(draft.Roles)+len(draft.Forms) != 0 {
		t.Fatalf("unexpected imported draft: %+v", draft)
	}
	if draft.Types[0].ID != "delivery" || draft.Types[1].ID != "check" || !draft.Types[1].IsTask ||
		draft.Types[0].FieldBindings[0].FieldID != priority.ID || !draft.Types[0].FieldBindings[0].Required ||
		draft.Types[1].FieldBindings[0].FieldID != priority.ID || draft.Types[1].FieldBindings[0].Required ||
		draft.Types[1].FieldBindings[1].FieldID != "note" || draft.Fields[0].Key != priority.Key || !reflect.DeepEqual(draft.Fields[0].Options, priority.Options) {
		t.Fatalf("types did not preserve independent bindings or shared field definition: %+v", draft)
	}
	if draft.Types[0].DefaultWorkflowID != draft.Workflows[0].ID || draft.Types[1].DefaultWorkflowID != draft.Workflows[1].ID ||
		draft.Workflows[0].ID == draft.Workflows[1].ID || draft.Workflows[0].InitialStatusID != "queued" ||
		!reflect.DeepEqual(draft.Workflows[0].Statuses, projectConfig.Types[0].Workflow.Statuses) ||
		len(draft.Workflows[0].Transitions) != 1 || draft.Workflows[0].Transitions[0].To != "sent" ||
		!reflect.DeepEqual(draft.Relations, projectConfig.Relations) {
		t.Fatalf("workflows or relations were not projected faithfully: %+v", draft)
	}
	stored, err := repo.SpaceDraft(ctx, actor, project.SpaceID)
	must(t, err)
	if !reflect.DeepEqual(stored, draft) {
		t.Fatalf("imported draft did not round-trip: %+v / %+v", stored, draft)
	}
	_, err = repo.ImportProjectSpaceDraft(ctx, actor, project.SpaceID, project.ID, 1)
	requireDomainError(t, err, http.StatusConflict, "stale_space_draft_revision")
	_, err = repo.ImportProjectSpaceDraft(ctx, actor, project.SpaceID, project.ID, draft.Revision)
	requireDomainError(t, err, http.StatusConflict, "space_draft_not_empty")
	after, err := repo.Workspace(ctx, actor, project.ID)
	must(t, err)
	var eventCountAfter int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id = $2`, actor.TenantID, project.ID).Scan(&eventCountAfter))
	if !reflect.DeepEqual(before, after) || eventCountBefore != eventCountAfter {
		t.Fatal("draft import changed project runtime or project events")
	}
	releases, err := repo.SpaceReleases(ctx, actor, project.SpaceID)
	must(t, err)
	if len(releases) != 0 {
		t.Fatalf("import unexpectedly published a release: %+v", releases)
	}
	release, err := repo.PublishSpaceDraft(ctx, actor, project.SpaceID, draft.Revision)
	must(t, err)
	if !reflect.DeepEqual(release.Configuration, draft) {
		t.Fatalf("release changed the imported configuration: %+v", release)
	}
	rollupsOnly, err := repo.SaveSpaceDraft(ctx, actor, project.SpaceID, store.SpaceConfiguration{Revision: draft.Revision, Rollups: []store.SpaceRollup{
		{ID: "checks", Name: "检查数", SourceTypeID: "delivery", Operation: "count", Path: []store.SpaceRollupHop{{Kind: "children", TypeID: "check"}}},
	}})
	must(t, err)
	_, err = repo.ImportProjectSpaceDraft(ctx, actor, project.SpaceID, project.ID, rollupsOnly.Revision)
	requireDomainError(t, err, http.StatusConflict, "space_draft_not_empty")
	empty, err := repo.SaveSpaceDraft(ctx, actor, project.SpaceID, store.SpaceConfiguration{Revision: rollupsOnly.Revision})
	must(t, err)

	type importResult struct {
		draft store.SpaceConfiguration
		err   error
	}
	results := make(chan importResult, 2)
	for range 2 {
		go func() {
			imported, err := repo.ImportProjectSpaceDraft(ctx, actor, project.SpaceID, project.ID, empty.Revision)
			results <- importResult{draft: imported, err: err}
		}()
	}
	var repeated store.SpaceConfiguration
	for range 2 {
		result := <-results
		if result.err == nil {
			if repeated.Revision != 0 {
				t.Fatal("both concurrent imports succeeded")
			}
			repeated = result.draft
			continue
		}
		requireDomainError(t, result.err, http.StatusConflict, "stale_space_draft_revision")
	}
	if repeated.Revision != empty.Revision+1 || !reflect.DeepEqual(draft.Workflows, repeated.Workflows) {
		t.Fatalf("reimport did not preserve deterministic workflows: %+v", repeated)
	}
	// Mark the current project revision as adopted to verify the import's source policy independently of the adoption command.
	_, err = db.ExecContext(ctx, `UPDATE project_config_revisions SET space_id = $4, space_release_revision = $5
		WHERE tenant_id = $1 AND project_id = $2 AND revision = $3`, actor.TenantID, project.ID, projectConfig.Revision, project.SpaceID, release.Revision)
	must(t, err)
	_, err = repo.ImportProjectSpaceDraft(ctx, actor, project.SpaceID, project.ID, repeated.Revision)
	requireDomainError(t, err, http.StatusConflict, "project_already_adopted")
}

func exerciseProjectSpaceDraftImportConflicts(t *testing.T, ctx context.Context, repo *store.Store, actor store.Principal) {
	t.Helper()
	field := store.Field{ID: "comment", Key: "comment", Name: "说明", Kind: "text"}
	for _, tc := range []struct {
		name  string
		field store.Field
	}{
		{"相同标识但定义不同", store.Field{ID: field.ID, Key: field.Key, Name: "数量", Kind: "number"}},
		{"相同键但标识不同", store.Field{ID: "notes", Key: field.Key, Name: field.Name, Kind: field.Kind}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			project, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: tc.name})
			must(t, err)
			config, err := repo.Config(ctx, actor, project.ID)
			must(t, err)
			config.Types = []store.Type{
				{ID: "ticket", Key: "ticket", Name: "工单", Fields: []store.Field{field}},
				{ID: "note", Key: "note", Name: "备注", Fields: []store.Field{tc.field}},
			}
			_, err = repo.PublishConfig(ctx, actor, project.ID, config)
			must(t, err)
			_, err = repo.ImportProjectSpaceDraft(ctx, actor, project.SpaceID, project.ID, 1)
			requireDomainError(t, err, http.StatusConflict, "space_import_field_conflict")
			if !strings.Contains(err.Error(), field.Key) || !strings.Contains(err.Error(), "工单") || !strings.Contains(err.Error(), "备注") {
				t.Fatalf("field collision message lacks actionable definition context: %v", err)
			}
			draft, err := repo.SpaceDraft(ctx, actor, project.SpaceID)
			must(t, err)
			if draft.Revision != 1 || len(draft.Fields)+len(draft.Types)+len(draft.Workflows) != 0 {
				t.Fatalf("failing import changed the draft: %+v", draft)
			}
		})
	}

	project, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "旧版流程"})
	must(t, err)
	config, err := repo.Config(ctx, actor, project.ID)
	must(t, err)
	config.Types = []store.Type{{ID: "ticket", Key: "ticket", Name: "工单", Workflow: &store.Workflow{
		InitialStatusID: "todo", Statuses: []store.WorkflowStatus{{ID: "todo", Name: "待处理", Category: "todo"}, {ID: "done", Name: "已完成", Category: "done"}},
	}}}
	_, err = repo.PublishConfig(ctx, actor, project.ID, config)
	must(t, err)
	draft, err := repo.ImportProjectSpaceDraft(ctx, actor, project.SpaceID, project.ID, 1)
	must(t, err)
	if len(draft.Workflows) != 1 || len(draft.Workflows[0].Statuses) != 2 || len(draft.Workflows[0].Transitions) != 0 {
		t.Fatalf("import changed legacy graph before publication: %+v", draft)
	}
	_, err = repo.PublishSpaceDraft(ctx, actor, project.SpaceID, draft.Revision)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_space_workflow_graph")
}
