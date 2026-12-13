package server_test

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestExactScheduleProofHTTPOnPostgres(t *testing.T) {
	w := newAuthzWorkItemWorld(t)
	draft := authzWorldResult(w.definitions.ProjectDefinitionDraft(w.ctx, w.adminActor, w.project.ID)).require(t)
	definition := draft.Configuration
	for i := range definition.Types {
		if definition.Types[i].ID == "public-plan-task" {
			definition.Types[i].RoleIDs = []string{"review-lead"}
			definition.Types[i].FieldBindings = []configmodel.ProjectFieldBinding{{FieldID: "notes-world", ReadRoleIDs: []string{"review-lead"}}}
		}
	}
	draft = authzWorldResult(w.definitions.SaveProjectDefinitionDraft(w.ctx, w.adminActor, w.project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: definition,
	})).require(t)
	authzWorldResult(w.definitions.PublishProjectDefinitionDraft(w.ctx, w.adminActor, w.project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})).require(t)
	authzWorldResult(w.definitions.SetProjectMember(w.ctx, w.adminActor, w.project.ID, w.editor.MemberID, "admin")).require(t)
	execOne := func(t *testing.T, sql string, args ...any) {
		t.Helper()
		r, err := w.db.ExecContext(w.ctx, sql, args...)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("fixture mutation affected %d rows: %v", n, err)
		}
	}
	grant := func(t *testing.T) {
		execOne(t, `INSERT INTO tenant_admins (tenant_id,member_id,role) VALUES ($1,$2,'admin')`, w.admin.TenantID, w.editor.MemberID)
	}
	grant(t)
	project := "/open/v1/projects/" + w.project.ID + "/records/"
	for _, timing := range []string{"before", "after"} {
		for _, kind := range []string{"hidden", "duration", "dependency", "revoked"} {
			t.Run(timing+"_"+kind, func(t *testing.T) {
				h := w.http
				h.t = t
				root := w.ticket(t.Name(), "", "1", false)
				other := createGanttTask(t, w, w.project.ID, root.ID, "public-plan-task", "Source", "2026-06-01", "2026-06-02")
				task := createGanttTask(t, w, w.project.ID, root.ID, "public-plan-task", "Target", "2026-06-03", "2026-06-04")
				planPath := project + root.ID + "/plan"
				previewPath, applyPath := planPath+"/schedule:preview", planPath+"/schedule:apply"
				read := func() planningbiz.RecordPlanRow {
					t.Helper()
					plan := configurationHTTPDecode[planningbiz.RecordPlan](h, http.MethodGet, planPath, w.reader, nil, http.StatusOK)
					for _, row := range plan.Rows {
						if row.RecordID == task.ID && row.Kind == "task" {
							return row
						}
					}
					t.Fatal("missing target task")
					return planningbiz.RecordPlanRow{}
				}
				before := read()
				scope := configurationHTTPDecode[planningbiz.RecordPlanScheduleScope](h, http.MethodGet, planPath+"/schedule-scope", w.reader, nil, http.StatusOK)
				if !before.ScheduleRevision.Valid() || len(scope.Plans) != 1 || len(scope.Plans[0].Activities) != 2 {
					t.Fatalf("missing scope or plan proof: %+v, %+v", before, scope)
				}
				matched := false
				for _, activity := range scope.Plans[0].Activities {
					if activity.RowID == before.ID {
						matched = activity.ScheduleRevision == before.ScheduleRevision
					} else if activity.ScheduleRevision == before.ScheduleRevision {
						t.Fatal("proof not scoped to its target")
					}
				}
				if !matched {
					t.Fatal("scope and ordinary row disagree")
				}
				if bytes.Contains(h.request(http.MethodGet, planPath, w.readOnly, nil, http.StatusOK), []byte("scheduleRevision")) {
					t.Fatal("non-administrator received schedule credentials")
				}
				change := map[string]any{
					"rowId": before.ID, "expectedScheduleRevision": before.ScheduleRevision,
					"schedule": planningbiz.Schedule{StartDate: "2026-06-08", DueDate: "2026-06-09"},
				}
				request := map[string]any{"direction": "forward", "change": change}
				h.expectProblem(http.MethodPost, previewPath, w.owner, request, http.StatusConflict, "stale_record_plan_schedule_draft")
				mutate := func() {
					t.Helper()
					switch kind {
					case "hidden":
						// Administrators may inspect the restricted field in detail, but
						// neither the plan nor its schedule scope projects this value.
						for _, id := range []string{root.ID, task.ID} {
							detail := configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodGet, project+id, w.owner, nil, http.StatusOK)
							h.request(http.MethodPatch, project+id, w.owner, map[string]any{"revision": detail.Revision, "values": map[string]string{"notes-world": "hidden-value"}}, http.StatusOK)
							if bytes.Contains(h.request(http.MethodGet, project+id, w.readOnly, nil, http.StatusOK), []byte("hidden-value")) {
								t.Fatal("restricted field exposed to viewer")
							}
						}
						for _, p := range []string{planPath, planPath + "/schedule-scope"} {
							if bytes.Contains(h.request(http.MethodGet, p, w.reader, nil, http.StatusOK), []byte("hidden-value")) {
								t.Fatal("restricted field on schedule read surface")
							}
						}
					case "duration":
						execOne(t, `UPDATE tasks SET base_duration_workdays=5 WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
							w.admin.TenantID, w.project.ID, task.ID)
					case "dependency":
						owner := configurationHTTPDecode[planningbiz.RecordPlan](h, http.MethodGet, planPath, w.owner, nil, http.StatusOK)
						var proof planningbiz.PlanActivityRevision
						for _, row := range owner.Rows {
							if row.ID == before.ID {
								proof = row.ActivityRevision
							}
						}
						linked := true
						h.request(http.MethodPatch, planPath+"/task-dependencies/"+task.ID, w.owner,
							planningbiz.UpdateRecordPlanTaskDependenciesInput{Revision: proof, Set: []planningbiz.TaskDependency{{
								PredecessorID: other.ID, Kind: "finish_to_start", ScheduleLinked: &linked,
							}}}, http.StatusOK)
					case "revoked":
						execOne(t, `DELETE FROM tenant_admins WHERE (tenant_id,member_id)=($1,$2)`, w.admin.TenantID, w.editor.MemberID)
						t.Cleanup(func() { grant(t) })
					}
				}
				if timing == "before" {
					mutate()
				}
				if timing == "before" && kind != "hidden" {
					if kind == "revoked" {
						h.expectProblem(http.MethodPost, previewPath, w.reader, request, http.StatusForbidden, "record_plan_schedule_authority_required")
					} else {
						h.expectProblem(http.MethodPost, previewPath, w.reader, request, http.StatusConflict, "stale_record_plan_schedule_draft")
					}
				} else {
					preview := configurationHTTPDecode[planningbiz.RecordPlanSchedulePreview](h, http.MethodPost, previewPath, w.reader, request, http.StatusOK)
					if len(preview.PreviewHash) != 64 || !before.Schedule.Equal(read().Schedule) {
						t.Fatal("preview lacks a hash or wrote the task")
					}
					if timing == "after" {
						mutate()
					}
					request["previewHash"] = preview.PreviewHash
					switch kind {
					case "revoked":
						h.expectProblem(http.MethodPost, applyPath, w.reader, request, http.StatusForbidden, "record_plan_schedule_authority_required")
					case "hidden":
						applied := configurationHTTPDecode[planningbiz.RecordPlanScheduleApplyResult](h, http.MethodPost, applyPath, w.reader, request, http.StatusOK)
						if applied.ChangedCount != 1 || applied.ApplicationID == "" {
							t.Fatalf("expected one committed task, got %+v", applied)
						}
					default:
						h.expectProblem(http.MethodPost, applyPath, w.reader, request, http.StatusConflict, "stale_record_plan_schedule_preview")
					}
				}
				after := read()
				if kind != "hidden" {
					if !after.Schedule.Equal(before.Schedule) {
						t.Fatalf("rejected edit overwrote task: %+v", after)
					}
					if kind == "revoked" {
						if after.ScheduleRevision != "" {
							t.Fatal("revoked actor still received a schedule proof")
						}
						return
					}
					if !after.ScheduleRevision.Valid() || after.ScheduleRevision == before.ScheduleRevision {
						t.Fatal("changed scheduling inputs did not invalidate the read proof")
					}
					change["expectedScheduleRevision"] = after.ScheduleRevision
					delete(request, "previewHash")
					h.request(http.MethodPost, previewPath, w.reader, request, http.StatusOK)
					return
				}
				if after.ScheduleRevision == before.ScheduleRevision || after.Schedule == nil || after.Schedule.StartDate != "2026-06-08" || after.Schedule.DueDate != "2026-06-09" {
					t.Fatalf("wrong committed dates: %+v", after)
				}
				for _, id := range []string{root.ID, task.ID} {
					if !bytes.Contains(h.request(http.MethodGet, project+id, w.owner, nil, http.StatusOK), []byte("hidden-value")) {
						t.Fatal("administrator cannot read back the concurrent field")
					}
				}
				var kept int
				if err := w.db.QueryRowContext(t.Context(), `SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)
					AND id IN ($3,$4) AND attributes->>'notes-world'='hidden-value'`, w.admin.TenantID, w.project.ID, root.ID, task.ID).Scan(&kept); err != nil || kept != 2 {
					t.Fatalf("concurrent data lost: %d, %v", kept, err)
				}
			})
		}
	}
}
