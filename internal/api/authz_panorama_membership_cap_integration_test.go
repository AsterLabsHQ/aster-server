package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/tools/testworld"
)

func TestFixedPanoramaMembershipLimitIgnoresFilteredPinHTTPOnPostgres(t *testing.T) {
	// Each membership mutation projects a fixture with over 5,000 pins.
	world := newAuthzWorkItemWorld(t, kratoshttp.Timeout(30*time.Second))
	const limit = 5000
	const firstSeed = "019232bc-0880-7000-8009-000000000001"
	template := world.ticket("固定记录模板", "", "1", false)
	visibleCandidate := world.ticket("达到上限后新增的可见记录", "", "2", false)
	filteredCandidate := authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID, workitemcontract.CreateWorkItemInput{
		TypeID: "ticket-world", Title: "读取权限允许但被来源筛选排除",
		Values: map[string]json.RawMessage{"state-world": json.RawMessage(`"later-world"`)},
	}, "")).require(t)
	const collection = "/open/v1/panorama-views"
	view := configurationHTTPDecode[viewscontract.PanoramaView](world.http, http.MethodPost, collection, world.owner, viewscontract.PanoramaViewInput{
		Name: "固定成员可见上限", SpaceID: world.project.SpaceID, Visibility: "shared", Scope: "fixed",
		Access: &viewscontract.ViewAccessSettings{Mode: "space", Grants: []viewscontract.ViewAccessGrant{
			{MemberID: world.editor.MemberID, Role: "collaborator"},
		}},
		Sources: []viewscontract.PanoramaViewSource{{ProjectID: world.project.ID, TypeID: "ticket-world",
			Filter: &viewscontract.RecordQueryFilter{FieldID: "state-world", Operator: "eq", Value: json.RawMessage(`"done-world"`)}}},
	}, http.StatusCreated)
	result := authzWorldResult(world.db.ExecContext(world.ctx, `WITH records_to_pin AS (
		INSERT INTO records (tenant_id,project_id,id,type_id,title,status,attributes,config_revision,flow_key,created_by_member_id)
		SELECT r.tenant_id,r.project_id,('019232bc-0880-7000-8009-' || lpad(to_hex(row_number),12,'0'))::uuid,
			r.type_id,format('可见固定记录 %s',row_number),r.status,r.attributes,r.config_revision,r.flow_key,r.created_by_member_id
		FROM records r CROSS JOIN generate_series(1,$5::integer) AS fixture(row_number)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		RETURNING tenant_id,project_id,id
	)
	INSERT INTO panorama_view_records (tenant_id,view_id,project_id,record_id)
	SELECT tenant_id,$4,project_id,id FROM records_to_pin`, world.admin.TenantID, world.project.ID, template.ID, view.ID, limit+1)).require(t)
	if count := authzWorldResult(result.RowsAffected()).require(t); count != limit+1 {
		t.Fatalf("expected %d visible fixture pins, inserted %d", limit+1, count)
	}
	addRawFilteredPin := authzWorldResult(world.db.ExecContext(world.ctx, `INSERT INTO panorama_view_records (tenant_id,view_id,project_id,record_id)
		VALUES ($1,$2,$3,$4)`, world.admin.TenantID, view.ID, world.project.ID, filteredCandidate.ID)).require(t)
	if count := authzWorldResult(addRawFilteredPin.RowsAffected()).require(t); count != 1 {
		t.Fatal("expected the filtered pin to be present initially")
	}
	rawPin := func(recordID string) bool {
		t.Helper()
		var pinned bool
		err := world.db.QueryRowContext(world.ctx, `SELECT EXISTS (SELECT 1 FROM panorama_view_records
			WHERE (tenant_id,view_id,project_id,record_id)=($1,$2,$3,$4))`,
			world.admin.TenantID, view.ID, world.project.ID, recordID).Scan(&pinned)
		if err != nil {
			t.Fatal(err)
		}
		return pinned
	}
	path := collection + "/" + view.ID
	membership := path + "/records"
	world.http.request(http.MethodGet, "/open/v1/projects/"+world.project.ID+"/records/"+filteredCandidate.ID, world.reader, nil, http.StatusOK)
	get := world.get(world.reader, path)
	read := func(scenario string) ([]testworld.Response, viewscontract.PanoramaView) {
		t.Helper()
		pages := captureAuthzWorld(t, scenario, get, http.StatusOK, 1)
		var current viewscontract.PanoramaView
		if err := json.Unmarshal(pages[0].Body, &current); err != nil || !current.CanEdit || !viewscontract.ValidPanoramaSettingsRevision(current.Revision) {
			t.Fatalf("invalid fixed view projection: %s (%v)", pages[0].Body, err)
		}
		return pages, current
	}
	baseline, current := read("over-cap view with filtered pin")
	ref := func(id string) viewscontract.PanoramaViewRecordRef {
		return viewscontract.PanoramaViewRecordRef{ProjectID: world.project.ID, RecordID: id}
	}
	payload := viewscontract.PanoramaViewMembershipInput{Revision: current.Revision, AddRecords: []viewscontract.PanoramaViewRecordRef{ref(filteredCandidate.ID)}}
	patch := world.query(http.MethodPatch, world.reader, "", func(string) (string, any) { return membership, payload })
	repeat := captureAuthzWorld(t, "add an already pinned filtered work item", patch, http.StatusOK, 1)
	removed := authzWorldResult(world.db.ExecContext(world.ctx, `DELETE FROM panorama_view_records
		WHERE (tenant_id,view_id,project_id,record_id)=($1,$2,$3,$4)`, world.admin.TenantID, view.ID, world.project.ID, filteredCandidate.ID)).require(t)
	if count := authzWorldResult(removed.RowsAffected()).require(t); count != 1 {
		t.Fatal("fixture did not remove its one filtered pin")
	}
	without, _ := read("over-cap view without filtered pin")
	if err := testworld.Equal(baseline, without); err != nil {
		t.Fatalf("toggling the filtered pin changed the view projection: %v", err)
	}
	added := captureAuthzWorld(t, "add the absent filtered work item", patch, http.StatusOK, 1)
	if err := testworld.Equal(repeat, added); err != nil {
		t.Fatalf("filtered pin occupancy changed the add response: %v", err)
	}
	if err := testworld.Equal(baseline, added); err != nil || !rawPin(filteredCandidate.ID) {
		t.Fatalf("successful filtered pin add must persist without a visible change: %v", err)
	}

	// Reduce to precisely 5000 visible pins, then attempt to increase the
	// visible count through the same endpoint. The failed write is atomic.
	capped := configurationHTTPDecode[viewscontract.PanoramaView](world.http, http.MethodPatch, membership, world.reader,
		viewscontract.PanoramaViewMembershipInput{Revision: current.Revision, RemoveRecords: []viewscontract.PanoramaViewRecordRef{ref(firstSeed)}}, http.StatusOK)
	if capped.Revision == current.Revision || rawPin(firstSeed) || rawPin(visibleCandidate.ID) {
		t.Fatalf("at-cap fixture did not remove the visible pin: %+v", capped)
	}
	world.http.expectProblem(http.MethodPatch, membership, world.reader, viewscontract.PanoramaViewMembershipInput{
		Revision: capped.Revision, AddRecords: []viewscontract.PanoramaViewRecordRef{ref(visibleCandidate.ID)},
	}, http.StatusConflict, "panorama_view_membership_limit")
	_, after := read("view after the rejected visible addition")
	if after.Revision != capped.Revision || rawPin(visibleCandidate.ID) || !rawPin(filteredCandidate.ID) {
		t.Fatalf("visible cap rejection changed membership: %+v", after)
	}
}
