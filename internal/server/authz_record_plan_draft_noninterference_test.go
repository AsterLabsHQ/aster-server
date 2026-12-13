package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationPlanDraftHTTPEditorNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	root := world.ticket("可编辑计划", "", "1", false)
	path := "/open/v1/projects/" + world.project.ID + "/records/" + root.ID + "/plan/draft"
	createTask := func(kind, title string) string {
		t.Helper()
		task := authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: title, OwnerID: root.ID,
		}, "")).require(t)
		return "record:" + task.ID
	}
	visibleRow := createTask("public-plan-task", "编辑者可见的计划行")
	editorQuery := world.get(world.reader, path)
	editorState := func(label string) ([]testworld.Response, planningbiz.RecordPlanDraft) {
		t.Helper()
		responses := captureAuthzWorld(t, label, editorQuery, http.StatusOK, 1)
		var draft planningbiz.RecordPlanDraft
		if err := json.Unmarshal(responses[0].Body, &draft); err != nil {
			t.Fatal(err)
		}
		if !draft.CanEdit || draft.CanPublish || draft.CanReset || len(draft.Revision) != 64 {
			t.Fatalf("%s returned wrong editor capabilities or revision: %+v", label, draft)
		}
		if strings.Contains(string(responses[0].Body), `"changesUnavailable"`) {
			t.Fatalf("%s exposed the removed draft availability flag", label)
		}
		return responses, draft
	}
	assertEqual := func(before, after []testworld.Response) {
		t.Helper()
		if err := testworld.Equal(before, after); err != nil {
			t.Fatal(err)
		}
	}
	adminState := func() planningbiz.RecordPlanDraft {
		t.Helper()
		return configurationHTTPDecode[planningbiz.RecordPlanDraft](world.http, http.MethodGet, path, world.owner, nil, http.StatusOK)
	}
	saveInput := func(revision planningbiz.RecordPlanDraftRevision, row, day string) planningbiz.SaveRecordPlanDraftInput {
		return planningbiz.SaveRecordPlanDraftInput{
			Revision: revision,
			Changes: []planningbiz.RecordPlanDraftEdit{{
				RowID: row,
				Dates: &planningbiz.RecordPlanDraftDates{StartDate: day, DueDate: day},
			}},
		}
	}
	save := func(auth string, revision planningbiz.RecordPlanDraftRevision, row, day string) planningbiz.RecordPlanDraft {
		t.Helper()
		return configurationHTTPDecode[planningbiz.RecordPlanDraft](world.http, http.MethodPatch, path, auth,
			saveInput(revision, row, day), http.StatusOK)
	}
	completeDenials := func(revision planningbiz.RecordPlanDraftRevision) []testworld.Response {
		t.Helper()
		review := planningbiz.PreviewRecordPlanDraftInput{Revision: revision}
		commands := []struct {
			suffix string
			input  any
			code   string
		}{
			{":reset", planningbiz.ResetRecordPlanDraftInput{Revision: revision}, "record_plan_draft_edit_forbidden"},
			{":preview", review, "record_plan_draft_edit_forbidden"},
			{":publish", planningbiz.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: review, PreviewHash: strings.Repeat("a", 64)},
				"record_plan_draft_publish_forbidden"},
		}
		var denials []testworld.Response
		for _, command := range commands {
			query := world.query(http.MethodPost, world.reader, "", func(string) (string, any) { return path + command.suffix, command.input })
			responses := captureAuthzWorld(t, command.suffix, query, http.StatusForbidden, 1)
			var problem struct{ Code string }
			if err := json.Unmarshal(responses[0].Body, &problem); err != nil || problem.Code != command.code {
				t.Fatalf("%s unexpected denial: %s (%v)", command.suffix, responses[0].Body, err)
			}
			denials = append(denials, responses[0])
		}
		return denials
	}

	emptyResponse, empty := editorState("empty draft")
	if len(empty.Changes) != 0 {
		t.Fatalf("draft is unexpectedly staged: %+v", empty)
	}
	emptyDenials := completeDenials(empty.Revision)
	const visibleDay, hiddenDay, newHiddenDay, newVisibleDay = "2027-01-12", "2027-02-01", "2027-02-02", "2027-01-13"
	world.http.expectProblem(http.MethodPatch, path, world.reader, saveInput(adminState().Revision, visibleRow, visibleDay),
		http.StatusConflict, "stale_record_plan_draft_revision")

	hiddenRow := createTask("private-plan-task", "编辑者不可见的计划行")
	hidden := save(world.owner, adminState().Revision, hiddenRow, hiddenDay)
	if len(hidden.Changes) != 1 || hidden.Changes[0].RowID != hiddenRow {
		t.Fatalf("fixture did not stage the private edit: %+v", hidden)
	}
	hiddenResponse, hiddenForEditor := editorState("draft with only a private edit")
	assertEqual(emptyResponse, hiddenResponse)
	assertEqual(emptyDenials, completeDenials(hiddenForEditor.Revision))
	// Whole-draft denials must not depend on being able to read the draft head.
	func() {
		lock := authzWorldResult(world.db.BeginTx(world.ctx, nil)).require(t)
		defer lock.Rollback()
		authzWorldResult(lock.ExecContext(world.ctx, "LOCK TABLE record_plan_drafts IN ACCESS EXCLUSIVE MODE")).require(t)
		assertEqual(emptyDenials, completeDenials(hiddenForEditor.Revision))
	}()

	// A token observed before the private edit remains valid for a visible save.
	visible := save(world.reader, empty.Revision, visibleRow, visibleDay)
	if len(visible.Changes) != 1 || visible.Changes[0].RowID != visibleRow || visible.Revision == empty.Revision {
		t.Fatalf("incremental editor save did not return only its visible change: %+v", visible)
	}
	var raw []byte
	if err := world.db.QueryRowContext(world.ctx, `SELECT COALESCE(jsonb_agg(cell ORDER BY row_id),'[]'::jsonb) FROM record_plan_draft_cells
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3)`, world.admin.TenantID, world.project.ID, root.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var cells []struct {
		Edit planningbiz.RecordPlanDraftEdit
	}
	if err := json.Unmarshal(raw, &cells); err != nil {
		t.Fatal(err)
	}
	persisted := make(map[string]string)
	for _, cell := range cells {
		if cell.Edit.Dates != nil {
			persisted[cell.Edit.RowID] = cell.Edit.Dates.StartDate
		}
	}
	if len(cells) != 2 || persisted[visibleRow] != visibleDay || persisted[hiddenRow] != hiddenDay {
		t.Fatal("incremental save lost the private edit or failed to save the visible edit")
	}

	visibleResponse, latest := editorState("one readable and one private edit")
	if latest.Revision != visible.Revision {
		t.Fatal("successful save returned a revision different from the next read")
	}
	save(world.owner, adminState().Revision, hiddenRow, newHiddenDay)
	changedPrivateResponse, _ := editorState("private edit changed again")
	assertEqual(visibleResponse, changedPrivateResponse)

	save(world.owner, adminState().Revision, visibleRow, newVisibleDay)
	world.http.expectProblem(http.MethodPatch, path, world.reader, saveInput(visible.Revision, visibleRow, visibleDay),
		http.StatusConflict, "stale_record_plan_draft_revision")

	_, concurrent := editorState("visible token shared by concurrent editors")
	type writeResult struct {
		response testworld.Response
		err      error
		day      string
	}
	start := make(chan struct{})
	results := make(chan writeResult, 2)
	for _, day := range []string{"2027-01-14", "2027-01-15"} {
		fetch := authzWorldFetch(world.http, http.MethodPatch, world.reader, func(string) (string, any) {
			return path, saveInput(concurrent.Revision, visibleRow, day)
		})
		go func() {
			<-start
			response, err := fetch("")
			results <- writeResult{response, err, day}
		}()
	}
	close(start)
	var winner string
	conflicts := 0
	for range 2 {
		write := <-results
		if write.err != nil {
			t.Fatal(write.err)
		}
		switch write.response.Status {
		case http.StatusOK:
			if winner != "" {
				t.Fatal("both concurrent writes consumed the same visible revision")
			}
			winner = write.day
		case http.StatusConflict:
			var problem struct{ Code string }
			if err := json.Unmarshal(write.response.Body, &problem); err != nil || problem.Code != "stale_record_plan_draft_revision" {
				t.Fatalf("wrong conflict response: %s (%v)", write.response.Body, err)
			}
			conflicts++
		default:
			t.Fatalf("concurrent save returned %d: %s", write.response.Status, write.response.Body)
		}
	}
	_, final := editorState("draft after concurrent edits")
	if winner == "" || conflicts != 1 || len(final.Changes) != 1 || final.Changes[0].Dates == nil ||
		final.Changes[0].Dates.StartDate != winner {
		t.Fatalf("concurrent writes did not retain exactly the winning visible edit: winner %q, conflicts %d, draft %+v", winner, conflicts, final)
	}

	beforeCapacity, capacityToken := editorState("before dormant draft cells")
	inserted := authzWorldResult(world.db.ExecContext(world.ctx, `INSERT INTO record_plan_draft_cells
		(tenant_id,project_id,record_id,row_id,cell)
		SELECT $1,$2,$3,row_id,jsonb_build_object('edit',jsonb_build_object(
			'rowId',row_id,'estimate',jsonb_build_object('minutes',5)),'base',jsonb_build_object('estimate','{}'::jsonb))
		FROM (SELECT 'record:019c0000-0000-7000-8000-' || lpad(to_hex(n),12,'0') AS row_id
			FROM generate_series(1,552) AS series(n)) dormant`,
		world.admin.TenantID, world.project.ID, root.ID)).require(t)
	if count := authzWorldResult(inserted.RowsAffected()).require(t); count != 552 {
		t.Fatalf("staged %d dormant rows, want 552", count)
	}
	afterCapacity, _ := editorState("after dormant draft cells")
	assertEqual(beforeCapacity, afterCapacity)
	changedAfterCapacity := save(world.reader, capacityToken.Revision, visibleRow, "2027-01-18")
	if len(changedAfterCapacity.Changes) != 1 || changedAfterCapacity.Revision == capacityToken.Revision {
		t.Fatalf("dormant rows changed the authorized save: %+v", changedAfterCapacity)
	}
	var dormantRows int
	if err := world.db.QueryRowContext(world.ctx, `SELECT count(*) FROM record_plan_draft_cells
		WHERE (tenant_id,project_id,record_id)=($1,$2,$3) AND row_id LIKE 'record:019c0000-0000-7000-8000-%'`,
		world.admin.TenantID, world.project.ID, root.ID).Scan(&dormantRows); err != nil || dormantRows != 552 {
		t.Fatalf("authorized save removed dormant rows: count=%d err=%v", dormantRows, err)
	}
}
