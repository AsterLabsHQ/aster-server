package server_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationCriticalPathHiddenDonorNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	authzWorldResult(newDefinitionTestService(world.db, world.identity).SetProjectMember(world.ctx, definitionActorForAPITest(t, world.admin), world.project.ID, world.editor.MemberID, "admin")).require(t)

	definition := workItemDeliveryDefinition("donor", "外部交付工作项", "填写说明")
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "public-plan-task", Key: "public-plan-task", Name: "公开工序", IsTask: true,
	})
	donor := authzWorldResult(createDefinedProject(world.ctx, world.definitions, world.adminActor,
		configmodel.CreateProjectInput{Name: "外部依赖项目", SpaceID: world.project.SpaceID}, definition)).require(t)
	root := world.ticket("本地关键路径", "", "1", false)
	donorRoot := authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, donor.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "ticket-donor", Title: "外部计划",
		Values: map[string]json.RawMessage{"state-donor": json.RawMessage(`"done-donor"`)},
	}, "")).require(t)
	createTask := func(projectID, rootID, title, start, due string) workitemmodel.Record {
		t.Helper()
		return authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, projectID, workitemmodel.CreateWorkItemInput{
			TypeID: "public-plan-task", OwnerID: rootID, Title: title,
			Schedule: &workitemmodel.Schedule{StartDate: start, DueDate: due},
		}, "")).require(t)
	}
	localTask := createTask(world.project.ID, root.ID, "本地任务", "2026-06-03", "2026-06-05")
	donorTask := createTask(donor.ID, donorRoot.ID, "不可见的外部后继", "2026-06-03", "2026-06-04")
	planPath := func(projectID, recordID string) string {
		return "/open/v1/projects/" + projectID + "/records/" + recordID + "/plan?criticalPath=true"
	}
	localPath := planPath(world.project.ID, root.ID)
	captureAuthzWorld(t, "donor is hidden from local admin", world.get(world.reader, planPath(donor.ID, donorRoot.ID)), http.StatusNotFound, 1)

	readPlan := func(t *testing.T, auth, label string) ([]testworld.Response, planningbiz.RecordPlan) {
		t.Helper()
		responses := captureAuthzWorld(t, label, world.get(auth, localPath), http.StatusOK, 1)
		var plan planningbiz.RecordPlan
		if err := json.Unmarshal(responses[0].Body, &plan); err != nil {
			t.Fatal(err)
		}
		if plan.CriticalPath == nil {
			t.Fatalf("%s did not compute the requested critical path", label)
		}
		return responses, plan
	}
	assertLocalFloat := func(t *testing.T, plan planningbiz.RecordPlan, want int) {
		t.Helper()
		for _, row := range plan.Rows {
			if row.ID == "record:"+localTask.ID {
				if row.CriticalPath == nil || row.CriticalPath.TotalFloatWorkdays == nil ||
					*row.CriticalPath.TotalFloatWorkdays != want || !row.CriticalPath.Critical {
					t.Fatalf("local task critical path = %+v, want critical with float %d", row.CriticalPath, want)
				}
				return
			}
		}
		t.Fatal("local task is missing from its own plan")
	}

	t.Run("inaccessible successor", func(t *testing.T) {
		before, initial := readPlan(t, world.reader, "no external dependency")
		if initial.Truncated || initial.CriticalPath.Partial {
			t.Fatalf("local admin should see a complete local plan before the dependency: %+v", initial.CriticalPath)
		}
		assertLocalFloat(t, initial, 0)
		_, adminBefore := readPlan(t, world.owner, "tenant admin before dependency")
		assertLocalFloat(t, adminBefore, 0)

		// Put the writable target in the donor project so creating the edge does
		// not advance the revision of any row visible in the local plan.
		linked := true
		proof := authzWorldResult(world.planning.RecordPlanActivityRevision(world.ctx, planningActorForAPITest(t, world.admin), donor.ID, donorRoot.ID, "record:"+donorTask.ID)).require(t)
		authzWorldResult(world.planning.UpdateCrossProjectPlanDependency(world.ctx, planningActorForAPITest(t, world.admin), donor.ID, donorRoot.ID,
			planningbiz.UpdateCrossProjectPlanDependencyInput{
				Revision: proof.Revision, TargetID: "record:" + donorTask.ID,
				Predecessor: planningdata.CrossProjectPlanEndpoint{ProjectID: world.project.ID, RootRecordID: root.ID, ActivityID: "record:" + localTask.ID},
				Kind:        "finish_to_start", ScheduleLinked: &linked,
			})).require(t)

		_, adminAfter := readPlan(t, world.owner, "tenant admin sees the successor constraint")
		if adminAfter.CriticalPath.Partial {
			t.Fatalf("tenant admin with both project grants should see a complete calculation: %+v", adminAfter.CriticalPath)
		}
		assertLocalFloat(t, adminAfter, -3)
		after, _ := readPlan(t, world.reader, "same local plan with hidden successor")
		if err := testworld.Equal(before, after); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("actual visible truncation", func(t *testing.T) {
		const maxVisibleTasks = 500
		insertTasks := func(first, last int) {
			t.Helper()
			result := authzWorldResult(world.db.ExecContext(world.ctx, `WITH bulk AS (
				INSERT INTO records (tenant_id, project_id, id, type_id, title, status, config_revision, flow_key, created_by_member_id)
				SELECT source.tenant_id, source.project_id, ('019232bc-0080-7000-8002-' || lpad(to_hex(n), 12, '0'))::uuid,
					source.type_id, '可见计划任务 ' || n, source.status,
					source.config_revision, source.flow_key, source.created_by_member_id
				FROM records source CROSS JOIN generate_series($5::integer, $6::integer) n
				WHERE (source.tenant_id,source.project_id,source.id)=($1,$2,$3) RETURNING tenant_id, project_id, id
			) INSERT INTO tasks (tenant_id, project_id, id, owner_id) SELECT tenant_id, project_id, id, $4 FROM bulk`,
				world.admin.TenantID, world.project.ID, localTask.ID, root.ID, first, last)).require(t)
			if inserted := authzWorldResult(result.RowsAffected()).require(t); inserted != int64(last-first+1) {
				t.Fatalf("inserted %d visible tasks, expected %d", inserted, last-first+1)
			}
		}
		insertTasks(1, maxVisibleTasks-1)
		_, atLimit := readPlan(t, world.owner, "visible plan exactly at its task cap")
		if atLimit.Truncated || atLimit.CriticalPath.Partial {
			t.Fatalf("the visible plan should be complete at its task cap: rows=%d path=%+v", len(atLimit.Rows), atLimit.CriticalPath)
		}

		insertTasks(maxVisibleTasks, maxVisibleTasks)
		_, capped := readPlan(t, world.owner, "visible plan exceeds its task cap")
		if !capped.Truncated || !capped.CriticalPath.Partial || len(capped.Rows) != len(atLimit.Rows) {
			t.Fatalf("visible truncation should mark the calculation partial: rows=%d truncated=%t path=%+v",
				len(capped.Rows), capped.Truncated, capped.CriticalPath)
		}
	})
}
