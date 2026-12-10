package store_test

import (
	"encoding/json"
	"testing"

	"ones.local/backend/internal/store"
)

func TestUnchangedStructuredFieldsNoOpPatchOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "语义比较空间")
	must(t, err)
	draft := sampleProjectDefinition()
	draft.Revision = 1
	draft.Fields = append(draft.Fields,
		store.ProjectField{ID: "window", Key: "window", Name: "窗口期", Kind: "date_range"},
		store.ProjectField{ID: "modules", Key: "modules", Name: "模块", Kind: "multi_select",
			Options: []store.Option{{ID: "m1", Label: "后端"}, {ID: "m2", Label: "前端"}}},
		store.ProjectField{ID: "tags", Key: "tags", Name: "标签", Kind: "tags"},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "window"},
		store.ProjectFieldBinding{FieldID: "modules"},
		store.ProjectFieldBinding{FieldID: "tags"},
	)
	draft, err = saveDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft)
	must(t, err)
	release, err := publishDefinitionFixtureDraft(ctx, repo, admin, space.ID, draft.Revision)
	must(t, err)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{
		Name:    "语义比较项目",
		SpaceID: space.ID,
	}, release.Revision)
	must(t, err)

	created, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: draft.Types[0].ID,
		Title:  "多值字段原样提交验证",
		Values: map[string]json.RawMessage{
			"window":  json.RawMessage(`{"startDate":"2026-12-01","endDate":"2026-12-10"}`),
			"modules": json.RawMessage(`["m1","m2"]`),
			"tags":    json.RawMessage(`["alpha","beta"]`),
		},
	}, "")
	must(t, err)

	var beforeEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND resource_id=$3 AND event_type='work_item.updated'`,
		admin.TenantID, project.ID, created.ID).Scan(&beforeEvents))

	// Submit compact JSON matching PG jsonb semantically.
	updated, err := updateRecordForTest(repo, ctx, admin, project.ID, created.ID, store.UpdateRecordInput{
		Revision: created.Revision,
		Values: map[string]json.RawMessage{
			"window":  json.RawMessage(`{"startDate":"2026-12-01","endDate":"2026-12-10"}`),
			"modules": json.RawMessage(`["m1","m2"]`),
			"tags":    json.RawMessage(`["alpha","beta"]`),
		},
	})
	must(t, err)
	if updated.Revision != created.Revision {
		t.Fatalf("unchanged structured fields bumped revision from %d to %d", created.Revision, updated.Revision)
	}

	var afterEvents int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events
		WHERE tenant_id=$1 AND project_id=$2 AND resource_id=$3 AND event_type='work_item.updated'`,
		admin.TenantID, project.ID, created.ID).Scan(&afterEvents))
	if afterEvents != beforeEvents {
		t.Fatalf("unchanged structured fields emitted %d work_item.updated event(s)", afterEvents-beforeEvents)
	}
}
