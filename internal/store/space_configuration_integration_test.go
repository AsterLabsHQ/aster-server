package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"ones.local/backend/internal/store"
)

func TestSpaceConfigurationOnPostgres(t *testing.T) {
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	connection, err := pgx.ParseConfig(dsn)
	must(t, err)
	adminDB := stdlib.OpenDB(*connection)
	defer adminDB.Close()
	schema := pgx.Identifier{fmt.Sprintf("ones_space_config_test_%d", time.Now().UnixNano())}.Sanitize()
	_, err = adminDB.ExecContext(ctx, "CREATE SCHEMA "+schema)
	must(t, err)
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := adminDB.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	connection.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*connection)
	defer db.Close()
	for range 2 {
		must(t, store.Migrate(ctx, db))
	}
	_, err = db.ExecContext(ctx, `INSERT INTO tenants VALUES ('config-tenant', '配置组织'), ('other-config-tenant', '另一组织');
		INSERT INTO users (id,display_name) VALUES ('019b76da-a804-7a87-858d-5ed207400001', '管理员'),
		('019b76da-a804-7a87-858d-5ed207400002', '普通成员'), ('019b76da-a804-7a87-858d-5ed207400003', '组织员工');
		INSERT INTO tenant_members (tenant_id,id,user_id) VALUES
		('config-tenant','owner','019b76da-a804-7a87-858d-5ed207400001'), ('config-tenant','reader','019b76da-a804-7a87-858d-5ed207400002'),
		('config-tenant','outsider','019b76da-a804-7a87-858d-5ed207400003'), ('other-config-tenant','owner','019b76da-a804-7a87-858d-5ed207400001');`)
	must(t, err)
	repo := store.New(db)
	actor := store.Principal{TenantID: "config-tenant", MemberID: "owner", RequestID: "publish-space-config"}

	t.Run("workspace draft and immutable releases", func(t *testing.T) {
		exerciseSpaceReleaseLifecycle(t, ctx, db, repo, actor)
	})
	t.Run("publication rejects invalid references", func(t *testing.T) {
		exerciseSpaceReleaseValidation(t, ctx, repo, actor)
	})
	t.Run("explicit legacy project draft import", func(t *testing.T) {
		exerciseProjectSpaceDraftImport(t, ctx, db, repo, actor)
	})
	t.Run("legacy fields reject identifier conflicts", func(t *testing.T) {
		exerciseProjectSpaceDraftImportConflicts(t, ctx, repo, actor)
	})
}

func exerciseSpaceReleaseLifecycle(t *testing.T, ctx context.Context, db *sql.DB, repo *store.Store, actor store.Principal) {
	t.Helper()
	space, err := repo.CreateSpace(ctx, actor, "研发空间")
	must(t, err)
	draft, err := repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	if draft.Revision != 1 || draft.Types == nil || draft.Fields == nil || draft.Roles == nil || draft.Relations == nil ||
		draft.Workflows == nil || draft.Forms == nil || len(draft.Types)+len(draft.Fields)+len(draft.Roles)+len(draft.Relations)+len(draft.Workflows)+len(draft.Forms) != 0 {
		t.Fatalf("blank space must expose empty draft arrays: %+v", draft)
	}
	reader := store.Principal{TenantID: actor.TenantID, MemberID: "reader"}
	outsider := store.Principal{TenantID: actor.TenantID, MemberID: "outsider"}
	_, err = repo.SetSpaceMember(ctx, actor, space.ID, reader.MemberID, "member")
	must(t, err)
	_, err = repo.SpaceDraft(ctx, reader, space.ID)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.SaveSpaceDraft(ctx, reader, space.ID, draft)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.PublishSpaceDraft(ctx, reader, space.ID, draft.Revision)
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
	_, err = repo.SpaceReleases(ctx, outsider, space.ID)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = repo.SpaceRelease(ctx, reader, space.ID, 1)
	requireDomainError(t, err, http.StatusNotFound, "space_release_not_found")
	releases, err := repo.SpaceReleases(ctx, reader, space.ID)
	must(t, err)
	if releases == nil || len(releases) != 0 {
		t.Fatalf("new space has unexpected releases: %+v", releases)
	}
	var projects int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE tenant_id = $1 AND space_id = $2`, actor.TenantID, space.ID).Scan(&projects))
	if projects != 0 {
		t.Fatalf("the configuration space unexpectedly has projects: %d", projects)
	}
	input := sampleSpaceConfiguration()
	input.Revision = draft.Revision
	saved, err := repo.SaveSpaceDraft(ctx, actor, space.ID, input)
	must(t, err)
	if saved.Revision != 2 || saved.Types[0].Name != "缺陷" || saved.Types[1].WorkflowIDs == nil {
		t.Fatalf("incorrect first draft revision or list normalization: %+v", saved)
	}
	_, err = repo.SaveSpaceDraft(ctx, actor, space.ID, input)
	requireDomainError(t, err, http.StatusConflict, "stale_space_draft_revision")
	_, err = repo.PublishSpaceDraft(ctx, actor, space.ID, input.Revision)
	requireDomainError(t, err, http.StatusConflict, "stale_space_draft_revision")
	stored, err := repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	if !reflect.DeepEqual(saved, stored) {
		t.Fatalf("saved draft did not round-trip: %+v / %+v", saved, stored)
	}
	first, err := repo.PublishSpaceDraft(ctx, actor, space.ID, saved.Revision)
	must(t, err)
	if first.Revision != 1 || first.DraftRevision != 2 || first.PublishedAt.IsZero() || !reflect.DeepEqual(first.Configuration, stored) ||
		!first.Configuration.Types[0].FieldBindings[0].Required || first.Configuration.Types[1].FieldBindings[0].Required ||
		string(first.Configuration.Types[0].FieldBindings[0].DefaultValue) == string(first.Configuration.Types[1].FieldBindings[0].DefaultValue) {
		t.Fatalf("first release lost independent bindings or draft provenance: %+v", first)
	}
	stored.Fields[0].Name = "紧急程度"
	stored.Types[0].DefaultWorkflowID = "hotfix"
	secondDraft, err := repo.SaveSpaceDraft(ctx, actor, space.ID, stored)
	must(t, err)
	replay, err := repo.PublishSpaceDraft(ctx, actor, space.ID, first.DraftRevision)
	must(t, err)
	if !reflect.DeepEqual(replay, first) {
		t.Fatalf("draft publish replay changed the original release: %+v", replay)
	}
	second, err := repo.PublishSpaceDraft(ctx, actor, space.ID, secondDraft.Revision)
	must(t, err)
	old, err := repo.SpaceRelease(ctx, reader, space.ID, first.Revision)
	must(t, err)
	releases, err = repo.SpaceReleases(ctx, reader, space.ID)
	must(t, err)
	if second.Revision != 2 || second.Configuration.Fields[0].Name != "紧急程度" || second.Configuration.Types[0].DefaultWorkflowID != "hotfix" ||
		!reflect.DeepEqual(old, first) || !reflect.DeepEqual(releases, []store.SpaceReleaseSummary{second.SpaceReleaseSummary, first.SpaceReleaseSummary}) {
		t.Fatalf("published versions are not immutable and scoped: old=%+v new=%+v list=%+v", old, second, releases)
	}

	other := store.Principal{TenantID: "other-config-tenant", MemberID: actor.MemberID}
	_, err = repo.SpaceRelease(ctx, other, space.ID, first.Revision)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
	_, err = db.ExecContext(ctx, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,'同 ID 空间')`, other.TenantID, space.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO space_members (tenant_id,space_id,member_id,role) VALUES ($1,$2,$3,'admin')`, other.TenantID, space.ID, other.MemberID)
	must(t, err)
	otherDraft, err := repo.SpaceDraft(ctx, other, space.ID)
	must(t, err)
	otherRelease, err := repo.PublishSpaceDraft(ctx, other, space.ID, otherDraft.Revision)
	must(t, err)
	if otherRelease.Revision != 1 || otherRelease.DraftRevision != 1 || len(otherRelease.Configuration.Types) != 0 {
		t.Fatalf("cross-tenant release with the same space ID read another tenant's configuration: %+v", otherRelease)
	}
	_, err = repo.SpaceRelease(ctx, other, space.ID, second.Revision)
	requireDomainError(t, err, http.StatusNotFound, "space_release_not_found")

	thirdDraft, err := repo.SaveSpaceDraft(ctx, actor, space.ID, secondDraft)
	must(t, err)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_config_outbox ADD CONSTRAINT test_reject_space_config_release
		CHECK ((payload->'data'->>'revision')::bigint < 3) NOT VALID`)
	must(t, err)
	_, publishErr := repo.PublishSpaceDraft(ctx, actor, space.ID, thirdDraft.Revision)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_config_outbox DROP CONSTRAINT test_reject_space_config_release`)
	must(t, err)
	if publishErr == nil {
		t.Fatal("publish should fail when its event fails to insert")
	}
	var auditCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM space_config_audit_events
		WHERE tenant_id=$1 AND space_id=$2 AND event_type='space.config_published'`, actor.TenantID, space.ID).Scan(&auditCount))
	_, err = repo.SpaceRelease(ctx, actor, space.ID, 3)
	requireDomainError(t, err, http.StatusNotFound, "space_release_not_found")
	if auditCount != 2 {
		t.Fatalf("the failed publication retained audit rows: %d", auditCount)
	}
	results := make(chan store.SpaceRelease, 2)
	errors := make(chan error, 2)
	for range 2 {
		go func() {
			release, err := repo.PublishSpaceDraft(ctx, actor, space.ID, thirdDraft.Revision)
			results <- release
			errors <- err
		}()
	}
	must(t, <-errors)
	must(t, <-errors)
	a, b := <-results, <-results
	if a.Revision != 3 || !reflect.DeepEqual(a, b) {
		t.Fatalf("concurrent publish yielded different releases: %+v / %+v", a, b)
	}
	var outboxCount, visibleShape int
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE e.event_type='space.config_published'
		AND e.payload->>'space_id'=$2 AND NOT (e.payload ? 'project_id')
		AND e.payload->'data'=jsonb_build_object('revision',a.release_revision) AND a.request_id=$3)
		FROM space_config_outbox e JOIN space_config_audit_events a ON a.id=e.event_id
		WHERE e.tenant_id=$1 AND e.space_id=$2 AND e.event_type='space.config_published'`, actor.TenantID, space.ID, actor.RequestID).Scan(&outboxCount, &visibleShape))
	if outboxCount != 3 || visibleShape != 3 {
		t.Fatalf("space audit/outbox was duplicated or leaked draft configuration: %d / %d", outboxCount, visibleShape)
	}
	must(t, repo.RemoveSpaceMember(ctx, actor, space.ID, reader.MemberID))
	_, err = repo.SpaceRelease(ctx, reader, space.ID, first.Revision)
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")
}

func exerciseSpaceReleaseValidation(t *testing.T, ctx context.Context, repo *store.Store, actor store.Principal) {
	t.Helper()
	space, err := repo.CreateSpace(ctx, actor, "验证空间")
	must(t, err)
	for _, test := range []struct {
		name   string
		code   string
		change func(*store.SpaceConfiguration)
	}{
		{"unknown field", "invalid_space_field_binding", func(c *store.SpaceConfiguration) { c.Types[0].FieldBindings[0].FieldID = "unknown" }},
		{"invalid option default", "invalid_space_field_default", func(c *store.SpaceConfiguration) {
			c.Types[0].FieldBindings[0].DefaultValue = json.RawMessage(`"missing"`)
		}},
		{"missing default workflow", "invalid_space_default_workflow", func(c *store.SpaceConfiguration) { c.Types[0].DefaultWorkflowID = "" }},
		{"unbound transition role", "invalid_space_transition_role", func(c *store.SpaceConfiguration) { c.Types[0].RoleIDs = []string{"developer"} }},
		{"wrong transition form context", "invalid_space_transition_form", func(c *store.SpaceConfiguration) { c.Forms[0].Context = "detail" }},
		{"wrong transition form type", "invalid_space_transition_form", func(c *store.SpaceConfiguration) { c.Forms[0].TypeID = "requirement" }},
		{"unbound form field", "invalid_space_form_field", func(c *store.SpaceConfiguration) { c.Types[0].FieldBindings = c.Types[0].FieldBindings[:1] }},
		{"relation field not on target", "invalid_space_relation_filter", func(c *store.SpaceConfiguration) { c.Types[1].FieldBindings = nil }},
		{"unknown status", "invalid_workflow_transition", func(c *store.SpaceConfiguration) { c.Workflows[1].Transitions[0].To = "missing" }},
		{"unreachable status", "invalid_space_workflow_graph", func(c *store.SpaceConfiguration) { c.Workflows[1].Transitions = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			current, err := repo.SpaceDraft(ctx, actor, space.ID)
			must(t, err)
			input := sampleSpaceConfiguration()
			input.Revision = current.Revision
			test.change(&input)
			draft, err := repo.SaveSpaceDraft(ctx, actor, space.ID, input)
			must(t, err)
			_, err = repo.PublishSpaceDraft(ctx, actor, space.ID, draft.Revision)
			requireDomainError(t, err, http.StatusBadRequest, test.code)
			stored, err := repo.SpaceDraft(ctx, actor, space.ID)
			must(t, err)
			if stored.Revision != draft.Revision {
				t.Fatalf("failed publication left the draft at an unexpected revision: %+v", stored)
			}
		})
	}
	releases, err := repo.SpaceReleases(ctx, actor, space.ID)
	must(t, err)
	if len(releases) != 0 {
		t.Fatalf("validation accepted unfinished configuration: %+v", releases)
	}
	current, err := repo.SpaceDraft(ctx, actor, space.ID)
	must(t, err)
	valid := sampleSpaceConfiguration()
	valid.Revision = current.Revision
	valid.Types[1].WorkflowIDs, valid.Types[1].DefaultWorkflowID = []string{"regular"}, "regular"
	valid.Workflows[0].Transitions = append(valid.Workflows[0].Transitions, store.SpaceWorkflowTransition{From: "closed", To: "open"})
	draft, err := repo.SaveSpaceDraft(ctx, actor, space.ID, valid)
	must(t, err)
	_, err = repo.PublishSpaceDraft(ctx, actor, space.ID, draft.Revision)
	must(t, err)
}

func sampleSpaceConfiguration() store.SpaceConfiguration {
	return store.SpaceConfiguration{
		Types: []store.SpaceType{
			{ID: "bug", Key: "bug", Name: "  缺陷  ",
				FieldBindings: []store.SpaceFieldBinding{{FieldID: "priority", Required: true, DefaultValue: json.RawMessage(`"urgent"`)}, {FieldID: "evidence"}},
				RoleIDs:       []string{"developer", "qa"}, WorkflowIDs: []string{"regular", "hotfix"}, DefaultWorkflowID: "regular"},
			{ID: "requirement", Key: "requirement", Name: "需求",
				FieldBindings: []store.SpaceFieldBinding{{FieldID: "priority", DefaultValue: json.RawMessage(`"normal"`)}}, RoleIDs: []string{"developer"}},
		},
		Fields: []store.SpaceField{
			{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []store.Option{{ID: "urgent", Label: "紧急"}, {ID: "normal", Label: "普通"}}},
			{ID: "evidence", Key: "evidence", Name: "验证意见", Kind: "text"},
		},
		Roles:     []store.SpaceRole{{ID: "developer", Key: "developer", Name: "开发", Multiple: true}, {ID: "qa", Key: "qa", Name: "质量确认"}},
		Relations: []store.Relation{{ID: "issue_requirement", Name: "关联需求", ReverseName: "关联缺陷", SourceTypeID: "bug", TargetTypeID: "requirement", TargetFieldID: "priority", TargetOptionID: "urgent"}},
		Workflows: []store.SpaceWorkflow{
			{ID: "regular", Key: "regular", Name: "常规处理", InitialStatusID: "open", Statuses: []store.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已关闭", Category: "done"},
			}, Transitions: []store.SpaceWorkflowTransition{{From: "open", To: "closed"}}},
			{ID: "hotfix", Key: "hotfix", Name: "紧急修复", InitialStatusID: "open", Statuses: []store.WorkflowStatus{
				{ID: "open", Name: "待处理", Category: "todo"}, {ID: "closed", Name: "已通过", Category: "done"},
			}, Transitions: []store.SpaceWorkflowTransition{{From: "open", To: "closed", RoleIDs: []string{"qa"}, FormID: "verify"}}},
		},
		Forms: []store.SpaceForm{{ID: "verify", Key: "verify", Name: "验证表单", TypeID: "bug", Context: "transition", Fields: []store.SpaceFormField{{FieldID: "evidence", Required: true}}}},
	}
}
