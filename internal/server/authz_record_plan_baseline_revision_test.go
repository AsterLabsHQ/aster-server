package server_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationPlanBaselineHidesCaptureRecordRevisionOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	draft := world.http.definitionDraft(world.owner, world.project.ID)
	definition := draft.read().Configuration
	definition.Types[0].Baseline = &configmodel.ProjectWorkItemBaselinePolicy{Enabled: true}
	draft.publish(draft.save(definition))

	root := world.ticket("Shared plan with a baseline", "private note", "1", false)
	planPath := "/open/v1/projects/" + world.project.ID + "/records/" + root.ID + "/plan"
	listPath := planPath + "/baselines"
	baseline := configurationHTTPDecode[planningbiz.RecordPlanBaselineSummary](world.http, http.MethodPost, listPath, world.owner,
		planningbiz.CreateRecordPlanBaselineInput{Name: "Approved schedule"}, http.StatusCreated)
	if baseline.ID == "" || baseline.RecordID != root.ID {
		t.Fatalf("baseline creation did not return its visible identity: %+v", baseline)
	}
	var captured int64
	if err := world.db.QueryRowContext(world.ctx, `SELECT record_revision FROM record_plan_baselines
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4)`,
		world.admin.TenantID, world.project.ID, root.ID, baseline.ID).Scan(&captured); err != nil {
		t.Fatal(err)
	}
	if captured != root.Revision || captured < 1 {
		t.Fatalf("internal capture provenance did not record the source row version: %d", captured)
	}
	paths := []string{listPath, listPath + "/" + baseline.ID, planPath + "?baselineId=" + baseline.ID}
	before := make([][]testworld.Response, len(paths))
	for i, path := range paths {
		before[i] = captureAuthzWorld(t, "baseline with original capture provenance", world.get(world.reader, path), http.StatusOK, 1)
	}
	// Model an otherwise identical captured snapshot after an inaccessible
	// root-field edit. Preserve the baseline's ID, rows, times, and live plan.
	result := authzWorldResult(world.db.ExecContext(world.ctx, `UPDATE record_plan_baselines SET record_revision=record_revision+1
		WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4)`,
		world.admin.TenantID, world.project.ID, root.ID, baseline.ID)).require(t)
	if updated := authzWorldResult(result.RowsAffected()).require(t); updated != 1 {
		t.Fatalf("fixture changed %d baseline stamps", updated)
	}
	for i, path := range paths {
		after := captureAuthzWorld(t, "baseline with inaccessible capture history", world.get(world.reader, path), http.StatusOK, 1)
		if err := testworld.Equal(before[i], after); err != nil {
			t.Errorf("capture row revision changed the public baseline at %s: %v", path, err)
		}
		if i < 2 && bytes.Contains(after[0].Body, []byte(`"recordRevision"`)) {
			t.Errorf("baseline exposes its capture row revision at %s: %s", path, after[0].Body)
		}
	}
}
