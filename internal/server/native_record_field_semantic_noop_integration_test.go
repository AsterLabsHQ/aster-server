package server_test

import (
	"encoding/json"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestUnchangedStructuredFieldsNoOpPatchOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "语义比较空间")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Fields = append(draft.Fields,
		configmodel.ProjectField{ID: "window", Key: "window", Name: "窗口期", Kind: "date_range"},
		configmodel.ProjectField{ID: "modules", Key: "modules", Name: "模块", Kind: "multi_select",
			Options: []configmodel.Option{{ID: "m1", Label: "后端"}, {ID: "m2", Label: "前端"}}},
		configmodel.ProjectField{ID: "tags", Key: "tags", Name: "标签", Kind: "tags"},
	)
	draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "window"},
		configmodel.ProjectFieldBinding{FieldID: "modules"},
		configmodel.ProjectFieldBinding{FieldID: "tags"},
	)
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name:    "语义比较项目",
		SpaceID: space.ID,
	}, release)
	must(t, err)

	created, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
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
	updated, err := updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, created.ID, workitemtx.UpdateRecordTxInput{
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
