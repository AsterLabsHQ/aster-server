package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/attachmentfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSQ6ConcurrentRecordCreationWaitsOnItsSeriesAndReceiptOnPostgres(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	world := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	subject := definitionActorForAPITest(t, actor)
	project, err := createAPITestProjectInOwnSpace(t, world, actor, configmodel.CreateProjectInput{Name: "并发创建取号", TemplateID: "software"})
	must(t, err)
	config, err := world.Definition.Config(t.Context(), subject, project.ID)
	must(t, err)
	config.RecordNumberSeries = []configmodel.RecordNumberSeries{
		{ID: "defects", Prefix: "BUG", TypeIDs: []string{"bug"}},
		{ID: "requirements", Prefix: "REQ", TypeIDs: []string{"requirement"}},
	}
	_, err = world.Definition.PublishConfig(t.Context(), subject, project.ID, projectContent(config))
	must(t, err)

	for _, tc := range []struct {
		name, key, code string
		samePayload     bool
	}{
		{name: "replay", key: "duplicate-create", code: "BUG-1", samePayload: true},
		{name: "conflict", key: "conflicting-create", code: "BUG-3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()

			tx, err := db.BeginTx(ctx, nil)
			must(t, err)
			defer tx.Rollback()
			var holder int
			must(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM project_record_number_series
				WHERE (tenant_id,project_id,id)=($1,$2,'defects') FOR NO KEY UPDATE`, actor.TenantID, project.ID).Scan(&holder))

			input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: tc.name, TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{Skip: true}}
			var first, duplicate workitemmodel.Record
			created := runOrdinaryCommand(func() error {
				var createErr error
				first, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, input, tc.key)
				return createErr
			})
			creator := pgfixture.WaitForBlockedStatement(t, ctx, db, holder, "UPDATE project_record_number_series", created)

			retry := input
			if !tc.samePayload {
				retry.Title = "同键异参"
			}
			replayed := runOrdinaryCommand(func() error {
				var createErr error
				duplicate, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, retry, tc.key)
				return createErr
			})
			pgfixture.WaitForBlockedStatement(t, ctx, db, creator, "work_item_create_receipt", replayed)

			var sameSeries workitemmodel.Record
			var sameSeriesDone <-chan error
			if tc.samePayload {
				sameSeriesInput := input
				sameSeriesInput.Title = "并发创建同一编号序列"
				sameSeriesDone = runOrdinaryCommand(func() error {
					var createErr error
					sameSeries, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, sameSeriesInput, "same-series-create")
					return createErr
				})
				pgfixture.WaitForBlockedStatement(t, ctx, db, creator, "UPDATE project_record_number_series", sameSeriesDone)

				var unrelated workitemmodel.Record
				must(t, awaitOrdinaryCommand(t, ctx, runOrdinaryCommand(func() error {
					var createErr error
					unrelated, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID,
						workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "独立编号序列", TaskTemplate: input.TaskTemplate}, "independent-create")
					return createErr
				})))
				if unrelated.DisplayCode != "REQ-1" {
					t.Fatalf("independent series assigned %q", unrelated.DisplayCode)
				}
			}

			must(t, tx.Commit())
			must(t, awaitOrdinaryCommand(t, ctx, created))
			if first.DisplayCode != tc.code {
				t.Fatalf("created item assigned %q, want %q", first.DisplayCode, tc.code)
			}
			err = awaitOrdinaryCommand(t, ctx, replayed)
			if tc.samePayload {
				must(t, err)
				must(t, awaitOrdinaryCommand(t, ctx, sameSeriesDone))
				if duplicate.ID != first.ID || duplicate.DisplayCode != first.DisplayCode {
					t.Fatalf("receipt replay returned a different work item or code: %+v / %+v", first, duplicate)
				}
				if sameSeries.DisplayCode != "BUG-2" {
					t.Fatalf("independent command in same series received %q, want BUG-2", sameSeries.DisplayCode)
				}
			} else {
				requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
			}

			var receipts, audits, outbox, relay int
			must(t, db.QueryRowContext(ctx, `SELECT
				(SELECT count(*) FROM idempotency_keys WHERE (tenant_id,project_id,operation,key)=($1,$2,'create_record',$3)),
				(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,event_type,resource_id)=($1,$2,'work_item.created',$4)),
				(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id,event_type)=($1,$2,'work_item.created')
					AND payload #>> '{resource,id}'=$4),
				(SELECT count(*) FROM event_relay_queue q JOIN event_outbox o USING(tenant_id,event_id)
					WHERE (q.tenant_id,q.scope_kind,q.scope_id,o.event_type)=($1,'project',$2,'work_item.created')
					AND o.payload #>> '{resource,id}'=$4)`, actor.TenantID, project.ID, tc.key, first.ID).
				Scan(&receipts, &audits, &outbox, &relay))
			if receipts != 1 || audits != 1 || outbox != 1 || relay != 1 {
				t.Fatalf("creation produced unexpected receipts or events: receipts=%d audits=%d outbox=%d relay=%d", receipts, audits, outbox, relay)
			}
		})
	}
	var numbers int
	must(t, db.QueryRowContext(t.Context(), `SELECT count(*) FROM records
		WHERE (tenant_id,project_id,number_series_id)=($1,$2,'defects') AND record_number BETWEEN 1 AND 3`,
		actor.TenantID, project.ID).Scan(&numbers))
	var next int
	must(t, db.QueryRowContext(t.Context(), `SELECT next_number FROM project_record_number_series
		WHERE (tenant_id,project_id,id)=($1,$2,'defects')`, actor.TenantID, project.ID).Scan(&next))
	if numbers != 3 || next != 4 {
		t.Fatalf("receipt race consumed noncontiguous numbers: issued=%d next=%d", numbers, next)
	}

	t.Run("explicit workflow roles", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		barrier, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer barrier.Rollback()
		var holder int
		must(t, barrier.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM projects
			WHERE (tenant_id,id)=($1,$2) FOR SHARE`, actor.TenantID, project.ID).Scan(&holder))

		createWithRoles := func(title string, out *workitemmodel.Record) <-chan error {
			return runOrdinaryCommand(func() error {
				var createErr error
				*out, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{
					TypeID: "requirement", WorkflowID: "requirement-node-flow", Title: title,
					TaskTemplate: &workitemmodel.CreateRecordTaskTemplateInput{Skip: true},
					RoleAssignments: map[string][]string{
						"requirement-planner": {actor.MemberID},
					},
				}, "")
				return createErr
			})
		}
		var first, second workitemmodel.Record
		firstDone := createWithRoles("第一条显式角色工作项", &first)
		firstPID := pgfixture.WaitForBlockedStatement(t, ctx, db, holder, "FOR UPDATE OF p, m", firstDone)
		secondDone := createWithRoles("第二条显式角色工作项", &second)
		pgfixture.WaitForBlockedStatement(t, ctx, db, firstPID, "FOR UPDATE OF p, m", secondDone)

		must(t, barrier.Commit())
		must(t, awaitOrdinaryCommand(t, ctx, firstDone))
		must(t, awaitOrdinaryCommand(t, ctx, secondDone))
		if first.ID == "" || second.ID == "" || first.ID == second.ID {
			t.Fatalf("expected two committed work items, got %q and %q", first.ID, second.ID)
		}
		for _, record := range []workitemmodel.Record{first, second} {
			if !slices.Equal(record.RoleAssignments["requirement-planner"], []string{actor.MemberID}) {
				t.Fatalf("work item %s lost its explicit workflow role: %v", record.ID, record.RoleAssignments)
			}
		}
	})

	t.Run("default task template", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		config, err := world.Definition.Config(ctx, subject, project.ID)
		must(t, err)
		index := slices.IndexFunc(config.TaskTemplates, func(template configmodel.TaskTemplate) bool {
			return template.ID == "requirement_delivery"
		})
		if index < 0 {
			t.Fatal("software template did not configure a requirement task template")
		}
		config.TaskTemplates[index].DefaultOnCreate = true
		_, err = world.Definition.PublishConfig(ctx, subject, project.ID, projectContent(config))
		must(t, err)

		tx, err := db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		var holder int
		must(t, tx.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM projects
			WHERE (tenant_id,id)=($1,$2) FOR SHARE`, actor.TenantID, project.ID).Scan(&holder))
		var created workitemmodel.Record
		done := runOrdinaryCommand(func() error {
			var createErr error
			created, createErr = createAPITestRecord(t, world.WorkItems, ctx, actor, project.ID,
				workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "创建并套用默认任务模板"}, "auto-task-template")
			return createErr
		})
		pgfixture.WaitForBlockedStatement(t, ctx, db, holder, "FOR UPDATE OF p, m", done)
		must(t, tx.Commit())
		must(t, awaitOrdinaryCommand(t, ctx, done))
		if application := created.TaskTemplateApplication; application == nil || len(application.TaskIDs) == 0 {
			t.Fatalf("configured default template was not applied: %+v", created)
		}
	})
}

func TestRecordCopyOnPostgres(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	store := attachmentfixture.Open(t, nil)
	world := projectfixture.New(db, workitemdata.WithFileStore(store))
	ctx := t.Context()
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	lin := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	zhou := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	chen := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	defAdmin := definitionActorForAPITest(t, admin)

	recordDBRevision := func(t *testing.T, projectID, recordID string) int64 {
		t.Helper()
		var rev int64
		must(t, db.QueryRowContext(ctx, `SELECT revision FROM records WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
			admin.TenantID, projectID, recordID).Scan(&rev))
		return rev
	}

	compactJSON := func(t *testing.T, raw json.RawMessage) string {
		t.Helper()
		var buf bytes.Buffer
		must(t, json.Compact(&buf, raw))
		return buf.String()
	}

	childTitlesInOrder := func(t *testing.T, projectID, ownerID string) []struct {
		id    string
		title string
	} {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT r.id::text, r.title FROM tasks t
			JOIN records r ON (r.tenant_id, r.project_id, r.id) = (t.tenant_id, t.project_id, t.id)
			WHERE (t.tenant_id, t.project_id, t.owner_id) = ($1, $2, $3) AND r.deleted_at IS NULL
			ORDER BY COALESCE(r.manual_rank, r.id::text) COLLATE "C", r.id`,
			admin.TenantID, projectID, ownerID)
		must(t, err)
		defer rows.Close()
		var out []struct {
			id    string
			title string
		}
		for rows.Next() {
			var item struct {
				id    string
				title string
			}
			must(t, rows.Scan(&item.id, &item.title))
			out = append(out, item)
		}
		must(t, rows.Err())
		return out
	}

	t.Run("full copy resets lifecycle and runs automation without raising source revision", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "完整复制空间")
		must(t, err)
		_, err = world.Definition.ReplaceSpaceBusinessLines(ctx, defAdmin, space.ID, definitionfixture.ReplaceBusinessLineDirectoryInput{
			Items: []definitionmodel.BusinessLineDefinition{
				{ID: "bl-main", Name: "主业务线", Active: true, RoutingKey: "main"},
			},
		})
		must(t, err)
		def := configmodel.ProjectDefinition{
			Roles: []configmodel.ProjectRoleDefinition{
				{ID: "lead", Key: "lead", Name: "负责人", Multiple: false},
				{ID: "qa", Key: "qa", Name: "测试", Multiple: true},
			},
			Workflows: []configmodel.ProjectWorkflow{{
				ID:              "story-flow",
				Key:             "story-flow",
				Name:            "需求流",
				InitialStatusID: "todo",
				Statuses: []configmodel.WorkflowStatus{
					{ID: "todo", Name: "待处理", Category: "todo"},
					{ID: "in_progress", Name: "进行中", Category: "in_progress"},
					{ID: "done", Name: "已完成", Category: "done"},
				},
				Transitions: []configmodel.ProjectWorkflowTransition{
					{From: "todo", To: "in_progress"},
					{From: "in_progress", To: "done"},
				},
			}},
			Fields: []configmodel.ProjectField{
				{ID: "description", Key: "description", Name: "描述", Kind: "rich_text"},
				{ID: "tags", Key: "tags", Name: "标签", Kind: "tags"},
				{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []configmodel.Option{{ID: "p1", Label: "P1"}}},
				{ID: "labels", Key: "labels", Name: "分类", Kind: "multi_select", Options: []configmodel.Option{{ID: "l1", Label: "L1"}, {ID: "l2", Label: "L2"}}},
				{ID: "owner_member", Key: "owner_member", Name: "对接人", Kind: "member"},
				{ID: "watchers", Key: "watchers", Name: "协作人", Kind: "multi_member"},
				{ID: "points", Key: "points", Name: "点数", Kind: "number"},
				{ID: "auto_flag", Key: "auto_flag", Name: "自动化标记", Kind: "boolean"},
			},
			Types: []configmodel.ProjectWorkItemType{
				{
					ID:                "story",
					Key:               "story",
					Name:              "需求",
					RoleIDs:           []string{"lead", "qa"},
					WorkflowIDs:       []string{"story-flow"},
					DefaultWorkflowID: "story-flow",
					FieldBindings: []configmodel.ProjectFieldBinding{
						{FieldID: "description"},
						{FieldID: "tags"},
						{FieldID: "priority"},
						{FieldID: "labels"},
						{FieldID: "owner_member"},
						{FieldID: "watchers"},
						{FieldID: "points"},
						{FieldID: "auto_flag"},
					},
				},
				{ID: "peer", Key: "peer", Name: "关联项"},
			},
			Relations: []configmodel.Relation{{
				ID: "relates", Name: "关联", ReverseName: "被关联", SourceTypeID: "story", TargetTypeID: "peer",
			}},
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "完整复制项目", SpaceID: space.ID}, def)
		must(t, err)
		cfg, err := world.Definition.Config(ctx, defAdmin, project.ID)
		must(t, err)
		cfg.RecordNumberSeries = []configmodel.RecordNumberSeries{{ID: "stories", Prefix: "STY", TypeIDs: []string{"story"}}}
		_, err = world.Definition.PublishConfig(ctx, defAdmin, project.ID, projectContent(cfg))
		must(t, err)
		for _, member := range []testworld.Actor{lin, zhou, chen} {
			_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, member.MemberID, "editor")
			must(t, err)
		}

		estimate := 120
		source, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:         "story",
			Title:          "原始需求",
			BusinessLineID: "bl-main",
			AssigneeIDs:    []string{lin.MemberID, zhou.MemberID},
			RoleAssignments: map[string][]string{
				"lead": {lin.MemberID},
				"qa":   {zhou.MemberID, chen.MemberID},
			},
			Schedule: &workitemmodel.Schedule{StartDate: "2026-06-01", DueDate: "2026-06-10", EstimateMinutes: &estimate},
			Values: map[string]json.RawMessage{
				"description":  json.RawMessage(`"详细说明"`),
				"tags":         json.RawMessage(`["backend","release"]`),
				"priority":     json.RawMessage(`"p1"`),
				"labels":       json.RawMessage(`["l1","l2"]`),
				"owner_member": json.RawMessage(`"lin"`),
				"watchers":     json.RawMessage(`["zhou","chen"]`),
				"points":       json.RawMessage(`8`),
			},
		}, "")
		must(t, err)
		inProgress := "in_progress"
		source, err = updateAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, source.ID, workitemtx.UpdateRecordTxInput{
			Revision: source.Revision,
			Status:   &inProgress,
		})
		must(t, err)
		peer, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "peer", Title: "外部关联"}, "")
		must(t, err)
		_, err = world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, source.ID, workitemmodel.CreateRecordCommentInput{Body: "历史评论"}, "")
		must(t, err)
		must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, lin), project.ID, source.ID, lin.MemberID, true))
		_, err = world.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateLinkInput{
			RelationID: "relates", SourceID: source.ID, TargetID: peer.ID,
		})
		must(t, err)

		scopes := []string{"events:read", "work_items:read", "work_items:write"}
		credential := installAutomationApp(t, world, admin, project, "复制自动化应用", "editor", scopes)
		_, err = world.Automation.PutAutomationRule(ctx, automationActorForAPITest(t, admin), project.ID, "copy-created-rule", automationmodel.AutomationRuleInput{
			Name:           "复制触发创建规则",
			InstallationID: credential.Installation.ID,
			Trigger:        automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "story"},
			Action:         automationmodel.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"auto_flag": json.RawMessage(`true`)}},
		})
		must(t, err)

		sourceRevBefore := recordDBRevision(t, project.ID, source.ID)
		copied, err := world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, source.ID, workitemmodel.CopyWorkItemInput{}, "")
		must(t, err)
		if copied.ID == "" || copied.ID == source.ID || source.DisplayCode != "STY-1" || copied.DisplayCode != "STY-2" {
			t.Fatalf("copy did not create a distinct work item and code: source=%+v copy=%+v", source, copied)
		}
		if copied.TypeID != "story" || copied.Title != "原始需求" || copied.Status != "todo" || copied.ArchivedAt != nil {
			t.Fatalf("unexpected copied core state: %+v", copied)
		}
		if !copied.Revision.Valid() || len(copied.DroppedFieldIDs) != 0 {
			t.Fatalf("unexpected revision or dropped fields: rev=%q dropped=%v", copied.Revision, copied.DroppedFieldIDs)
		}
		if copied.BusinessLineID != "bl-main" || !slices.Equal(copied.AssigneeIDs, []string{lin.MemberID, zhou.MemberID}) {
			t.Fatalf("business line or assignees mismatch: bl=%q assignees=%v", copied.BusinessLineID, copied.AssigneeIDs)
		}
		if !slices.Equal(copied.RoleAssignments["lead"], []string{lin.MemberID}) || !slices.Equal(copied.RoleAssignments["qa"], []string{chen.MemberID, zhou.MemberID}) {
			t.Fatalf("role assignments mismatch: %v", copied.RoleAssignments)
		}
		if copied.Schedule == nil || copied.Schedule.StartDate != "2026-06-01" || copied.Schedule.DueDate != "2026-06-10" ||
			copied.Schedule.EstimateMinutes == nil || *copied.Schedule.EstimateMinutes != 120 {
			t.Fatalf("schedule mismatch: %+v", copied.Schedule)
		}
		for fieldID, wantRaw := range map[string]string{
			"description":  `"详细说明"`,
			"tags":         `["backend","release"]`,
			"priority":     `"p1"`,
			"labels":       `["l1","l2"]`,
			"owner_member": `"lin"`,
			"watchers":     `["zhou","chen"]`,
			"points":       `8`,
		} {
			if got := compactJSON(t, copied.Values[fieldID]); got != wantRaw {
				t.Fatalf("field %s = %s, want %s", fieldID, got, wantRaw)
			}
		}
		comments, err := world.WorkItems.RecordComments(ctx, workItemActorForAPITest(t, admin), project.ID, copied.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		followers, err := world.WorkItems.RecordFollowers(ctx, workItemActorForAPITest(t, admin), project.ID, copied.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		links, err := world.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, admin), project.ID, copied.ID, workitemmodel.RecordLinkQueryInput{})
		must(t, err)
		if len(comments.Items) != 0 || len(followers.Items) != 0 || len(links.Items) != 0 {
			t.Fatalf("comments/followers/links should not be copied: comments=%d followers=%d links=%d",
				len(comments.Items), len(followers.Items), len(links.Items))
		}
		history, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, admin), project.ID, copied.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		if len(history.Items) != 1 || history.Items[0].Type != "work_item.created" {
			t.Fatalf("expected only work_item.created in copy history, got %+v", history.Items)
		}
		for range 10 {
			advanced, err := world.Automation.RunNextAutomation(ctx)
			must(t, err)
			if !advanced {
				break
			}
		}
		afterAuto, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, copied.ID)
		must(t, err)
		if string(afterAuto.Values["auto_flag"]) != "true" {
			t.Fatalf("expected work_item.created automation to fire on copy, got values=%v", afterAuto.Values)
		}

		customTitle := "自定义副本标题"
		renamed, err := world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, source.ID, workitemmodel.CopyWorkItemInput{Title: &customTitle}, "")
		must(t, err)
		if renamed.Title != customTitle {
			t.Fatalf("renamed copy title = %q, want %q", renamed.Title, customTitle)
		}
		if gotRev := recordDBRevision(t, project.ID, source.ID); gotRev != sourceRevBefore {
			t.Fatalf("copy modified source revision: before=%d after=%d", sourceRevBefore, gotRev)
		}
	})

	t.Run("non-interference for hidden fields and hidden subtasks, readonly default, and hidden required field", func(t *testing.T) {
		runWorld := func(t *testing.T, withHidden bool) (workitemmodel.CopyWorkItemResult, []string, string, string, configmodel.ProjectDefinition) {
			t.Helper()
			space, err := world.Definition.CreateSpace(ctx, defAdmin, fmt.Sprintf("非干涉空间-%v", withHidden))
			must(t, err)
			adminGroup, err := world.Definition.CreateSpaceUserGroup(ctx, defAdmin, space.ID, identitymodel.CreateTenantPermissionGroupInput{
				Name:      "仅管理员组",
				MemberIDs: []string{admin.MemberID},
			})
			must(t, err)
			def := configmodel.ProjectDefinition{
				Fields: []configmodel.ProjectField{
					{ID: "public_note", Key: "public_note", Name: "公开备注", Kind: "text"},
					{ID: "readonly_field", Key: "readonly_field", Name: "只读字段", Kind: "text"},
					{ID: "secret_field", Key: "secret_field", Name: "隐藏字段", Kind: "select", Options: []configmodel.Option{{ID: "s1", Label: "S1"}}},
				},
				Types: []configmodel.ProjectWorkItemType{
					{
						ID:   "story",
						Key:  "story",
						Name: "需求",
						FieldBindings: []configmodel.ProjectFieldBinding{
							{FieldID: "public_note"},
							{FieldID: "readonly_field", DefaultValue: json.RawMessage(`"from-default"`), WriteGroupIDs: []string{adminGroup.ID}},
							{FieldID: "secret_field", ReadGroupIDs: []string{adminGroup.ID}, WriteGroupIDs: []string{adminGroup.ID}},
						},
					},
					{ID: "task", Key: "task", Name: "可见子任务", IsTask: true},
					{ID: "secret_task", Key: "secret_task", Name: "隐藏子任务", IsTask: true, ReadGroupIDs: []string{adminGroup.ID}},
				},
			}
			project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: fmt.Sprintf("非干涉项目-%v", withHidden), SpaceID: space.ID}, def)
			must(t, err)
			_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, lin.MemberID, "editor")
			must(t, err)

			values := map[string]json.RawMessage{
				"public_note":    json.RawMessage(`"visible-value"`),
				"readonly_field": json.RawMessage(`"admin-override"`),
			}
			if withHidden {
				values["secret_field"] = json.RawMessage(`"s1"`)
			}
			source, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: "story",
				Title:  "源需求",
				Values: values,
			}, "")
			must(t, err)
			_, err = createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: "task", Title: "可见子项", OwnerID: source.ID,
			}, "")
			must(t, err)
			if withHidden {
				hiddenSub, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
					TypeID: "secret_task", Title: "隐藏子项", OwnerID: source.ID,
				}, "")
				must(t, err)
				_, err = createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
					TypeID: "task", Title: "隐藏子项下的子任务", OwnerID: hiddenSub.ID,
				}, "")
				must(t, err)
				// Also retire the hidden field's selected option so a leak would surface in droppedFieldIds.
				def.Fields[2].Options = []configmodel.Option{{ID: "s2", Label: "S2"}}
				_, err = publishAPITestDefinition(ctx, world.Definition, defAdmin, project.ID, def)
				must(t, err)
			}

			copied, err := world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, lin), project.ID, source.ID, workitemmodel.CopyWorkItemInput{IncludeSubtasks: true}, "")
			must(t, err)
			children := childTitlesInOrder(t, project.ID, copied.ID)
			titles := make([]string, len(children))
			for i, child := range children {
				titles[i] = child.title
			}
			return copied, titles, project.ID, source.ID, def
		}

		withHidden, withChildren, hiddenProjectID, hiddenSourceID, hiddenDef := runWorld(t, true)
		withoutHidden, withoutChildren, _, _, _ := runWorld(t, false)
		if withHidden.TypeID != withoutHidden.TypeID || withHidden.Title != withoutHidden.Title ||
			withHidden.Status != withoutHidden.Status || !reflect.DeepEqual(withHidden.Values, withoutHidden.Values) ||
			!slices.Equal(withHidden.DroppedFieldIDs, withoutHidden.DroppedFieldIDs) ||
			!slices.Equal(withChildren, withoutChildren) {
			t.Fatalf("hidden data leaked into copy response:\nwith:    %+v children=%v\nwithout: %+v children=%v",
				withHidden, withChildren, withoutHidden, withoutChildren)
		}
		if compactJSON(t, withHidden.Values["public_note"]) != `"visible-value"` || compactJSON(t, withHidden.Values["readonly_field"]) != `"from-default"` {
			t.Fatalf("unexpected visible/readonly values: %v", withHidden.Values)
		}
		if _, leaked := withHidden.Values["secret_field"]; leaked || len(withHidden.DroppedFieldIDs) != 0 || !slices.Equal(withChildren, []string{"可见子项"}) {
			t.Fatalf("unexpected secret leakage: values=%v dropped=%v children=%v", withHidden.Values, withHidden.DroppedFieldIDs, withChildren)
		}

		// When a hidden field is required at creation with no default, normal creation error applies without leaking its ID.
		hiddenDef.Types[0].FieldBindings[2].Required = true
		_, err := publishAPITestDefinition(ctx, world.Definition, defAdmin, hiddenProjectID, hiddenDef)
		must(t, err)
		_, err = world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, lin), hiddenProjectID, hiddenSourceID, workitemmodel.CopyWorkItemInput{}, "")
		requireFieldError(t, err, "required_field")
	})

	t.Run("dropped values for removed option, removed field, attachment, and departed member", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "失效配置复制空间")
		must(t, err)
		adminGroup, err := world.Definition.CreateSpaceUserGroup(ctx, defAdmin, space.ID, identitymodel.CreateTenantPermissionGroupInput{
			Name:      "管理员私有组",
			MemberIDs: []string{admin.MemberID},
		})
		must(t, err)
		def := configmodel.ProjectDefinition{
			Fields: []configmodel.ProjectField{
				{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []configmodel.Option{{ID: "p1", Label: "P1"}, {ID: "p2", Label: "P2"}}},
				{ID: "labels", Key: "labels", Name: "标签组", Kind: "multi_select", Options: []configmodel.Option{{ID: "l1", Label: "L1"}, {ID: "l2", Label: "L2"}}},
				{ID: "owner_member", Key: "owner_member", Name: "单一成员", Kind: "member"},
				{ID: "watchers", Key: "watchers", Name: "多成员", Kind: "multi_member"},
				{ID: "legacy_field", Key: "legacy_field", Name: "旧字段", Kind: "text"},
				{ID: "secret_removed", Key: "secret_removed", Name: "隐藏旧字段", Kind: "text"},
				{ID: "docs", Key: "docs", Name: "附件", Kind: "attachment"},
			},
			Types: []configmodel.ProjectWorkItemType{{
				ID:   "story",
				Key:  "story",
				Name: "需求",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "priority"},
					{FieldID: "labels"},
					{FieldID: "owner_member"},
					{FieldID: "watchers"},
					{FieldID: "legacy_field"},
					{FieldID: "secret_removed", ReadGroupIDs: []string{adminGroup.ID}, WriteGroupIDs: []string{adminGroup.ID}},
					{FieldID: "docs"},
				},
			}},
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "失效配置复制项目", SpaceID: space.ID}, def)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, lin.MemberID, "editor")
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, zhou.MemberID, "editor")
		must(t, err)

		uploaded := uploadAPITestAttachment(t, db, store, world, admin, project.ID, "spec.txt", []byte("copy-spec"))
		source, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:      "story",
			Title:       "包含失效引用的源",
			AssigneeIDs: []string{lin.MemberID, zhou.MemberID},
			Values: map[string]json.RawMessage{
				"priority":       json.RawMessage(`"p2"`),
				"labels":         json.RawMessage(`["l1","l2"]`),
				"owner_member":   json.RawMessage(`"zhou"`),
				"watchers":       json.RawMessage(`["lin","zhou"]`),
				"legacy_field":   json.RawMessage(`"retired"`),
				"secret_removed": json.RawMessage(`"classified"`),
				"docs":           attachmentFieldValue(t, uploaded.ID),
			},
		}, "")
		must(t, err)

		must(t, world.Definition.RemoveProjectMember(ctx, defAdmin, project.ID, zhou.MemberID))
		def.Fields[0].Options = []configmodel.Option{{ID: "p1", Label: "P1"}}
		def.Fields[1].Options = []configmodel.Option{{ID: "l1", Label: "L1"}}
		def.Fields = []configmodel.ProjectField{def.Fields[0], def.Fields[1], def.Fields[2], def.Fields[3], def.Fields[6]}
		def.Types[0].FieldBindings = []configmodel.ProjectFieldBinding{
			{FieldID: "priority"},
			{FieldID: "labels"},
			{FieldID: "owner_member"},
			{FieldID: "watchers"},
			{FieldID: "docs"},
		}
		_, err = publishAPITestDefinition(ctx, world.Definition, defAdmin, project.ID, def)
		must(t, err)

		copied, err := world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, lin), project.ID, source.ID, workitemmodel.CopyWorkItemInput{}, "")
		must(t, err)
		if !slices.Equal(copied.AssigneeIDs, []string{lin.MemberID}) {
			t.Fatalf("assignees = %v, want [%s]", copied.AssigneeIDs, lin.MemberID)
		}
		if compactJSON(t, copied.Values["labels"]) != `["l1"]` || compactJSON(t, copied.Values["watchers"]) != `["lin"]` {
			t.Fatalf("surviving multi-value items mismatch: labels=%s watchers=%s", copied.Values["labels"], copied.Values["watchers"])
		}
		for _, dropped := range []string{"priority", "owner_member", "legacy_field", "secret_removed", "docs"} {
			if _, exists := copied.Values[dropped]; exists {
				t.Fatalf("dropped field %s should be absent from copy values: %s", dropped, copied.Values[dropped])
			}
		}
		wantDropped := []string{"docs", "labels", "legacy_field", "owner_member", "priority", "watchers"}
		if !slices.Equal(copied.DroppedFieldIDs, wantDropped) {
			t.Fatalf("droppedFieldIds = %v, want %v", copied.DroppedFieldIDs, wantDropped)
		}
		var bindings int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_file_bindings WHERE (tenant_id, project_id, file_id) = ($1, $2, $3)`,
			admin.TenantID, project.ID, uploaded.ID).Scan(&bindings))
		if bindings != 1 {
			t.Fatalf("attachment binding count = %d, want 1 (source only)", bindings)
		}
	})

	t.Run("idempotent retry replays result and rejects conflicting payloads", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "复制幂等空间")
		must(t, err)
		def := configmodel.ProjectDefinition{
			Fields: []configmodel.ProjectField{
				{ID: "priority", Key: "priority", Name: "优先级", Kind: "select", Options: []configmodel.Option{{ID: "p1", Label: "P1"}, {ID: "p2", Label: "P2"}}},
			},
			Types: []configmodel.ProjectWorkItemType{{
				ID: "story", Key: "story", Name: "需求", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "priority"}},
			}},
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "复制幂等项目", SpaceID: space.ID}, def)
		must(t, err)
		firstSrc, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: "源一", Values: map[string]json.RawMessage{"priority": json.RawMessage(`"p2"`)},
		}, "")
		must(t, err)
		secondSrc, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: "源二",
		}, "")
		must(t, err)
		def.Fields[0].Options = []configmodel.Option{{ID: "p1", Label: "P1"}}
		_, err = publishAPITestDefinition(ctx, world.Definition, defAdmin, project.ID, def)
		must(t, err)

		title := "幂等副本"
		first, err := world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, firstSrc.ID,
			workitemmodel.CopyWorkItemInput{Title: &title}, "copy-idem-key")
		must(t, err)
		replay, err := world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, firstSrc.ID,
			workitemmodel.CopyWorkItemInput{Title: &title}, "copy-idem-key")
		must(t, err)
		if replay.ID != first.ID || replay.DisplayCode != first.DisplayCode || replay.Revision != first.Revision ||
			!slices.Equal(replay.DroppedFieldIDs, first.DroppedFieldIDs) {
			t.Fatalf("idempotent replay diverged: first=%+v replay=%+v", first, replay)
		}

		otherTitle := "不同标题"
		_, err = world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, firstSrc.ID,
			workitemmodel.CopyWorkItemInput{Title: &otherTitle}, "copy-idem-key")
		requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
		_, err = world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, firstSrc.ID,
			workitemmodel.CopyWorkItemInput{Title: &title, IncludeSubtasks: true}, "copy-idem-key")
		requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
		_, err = world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, secondSrc.ID,
			workitemmodel.CopyWorkItemInput{Title: &title}, "copy-idem-key")
		requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")

		var receipts, outbox int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM idempotency_keys WHERE (tenant_id, project_id, operation, key) = ($1, $2, 'copy_record', 'copy-idem-key')),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id, event_type) = ($1, $2, 'work_item.created')
				AND payload #>> '{resource,id}' = $3)`, admin.TenantID, project.ID, first.ID).Scan(&receipts, &outbox))
		if receipts != 1 || outbox != 1 {
			t.Fatalf("unexpected receipts=%d outbox=%d", receipts, outbox)
		}
	})

	t.Run("subtask tree preserves order up to 100 and fails atomically at 101", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "子任务复制空间")
		must(t, err)
		adminGroup, err := world.Definition.CreateSpaceUserGroup(ctx, defAdmin, space.ID, identitymodel.CreateTenantPermissionGroupInput{
			Name:      "子任务管理员组",
			MemberIDs: []string{admin.MemberID},
		})
		must(t, err)
		def := configmodel.ProjectDefinition{
			Types: []configmodel.ProjectWorkItemType{
				{ID: "story", Key: "story", Name: "需求"},
				{ID: "task", Key: "task", Name: "子任务", IsTask: true},
				{ID: "secret_task", Key: "secret_task", Name: "隐藏子任务", IsTask: true, ReadGroupIDs: []string{adminGroup.ID}},
			},
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "子任务复制项目", SpaceID: space.ID}, def)
		must(t, err)
		cfg, err := world.Definition.Config(ctx, defAdmin, project.ID)
		must(t, err)
		cfg.RecordNumberSeries = []configmodel.RecordNumberSeries{{ID: "all", Prefix: "SUB", TypeIDs: []string{"story", "task", "secret_task"}}}
		_, err = world.Definition.PublishConfig(ctx, defAdmin, project.ID, projectContent(cfg))
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, lin.MemberID, "editor")
		must(t, err)

		root, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "story", Title: "百项父需求"}, "")
		must(t, err)
		s1, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "S1", OwnerID: root.ID}, "")
		must(t, err)
		s2, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "S2", OwnerID: root.ID}, "")
		must(t, err)
		s3, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "S3", OwnerID: root.ID}, "")
		must(t, err)
		// Move S3 before S1 so the rank order under root is [S3, S1, S2].
		must(t, world.WorkItems.RankRecords(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordRankInput{
			RecordIDs: []string{s3.ID},
			Placement: workitemmodel.RecordPlacement{BeforeID: s1.ID},
		}))
		g1, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "G1", OwnerID: s3.ID}, "")
		must(t, err)
		g2, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "G2", OwnerID: s3.ID}, "")
		must(t, err)
		must(t, world.WorkItems.RankRecords(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.RecordRankInput{
			RecordIDs: []string{g2.ID},
			Placement: workitemmodel.RecordPlacement{BeforeID: g1.ID},
		}))
		for i := range 95 {
			_, err = createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
				TypeID: "task", Title: fmt.Sprintf("Leaf-%02d", i+1), OwnerID: s1.ID,
			}, "")
			must(t, err)
		}
		// Hidden 101st subtask in DB must not count against caller's 100 readable subtasks.
		_, err = createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "secret_task", Title: "Hidden-101", OwnerID: root.ID,
		}, "")
		must(t, err)

		rootRevBefore := recordDBRevision(t, project.ID, root.ID)
		copied, err := world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, lin), project.ID, root.ID, workitemmodel.CopyWorkItemInput{IncludeSubtasks: true}, "")
		must(t, err)
		direct := childTitlesInOrder(t, project.ID, copied.ID)
		if len(direct) != 3 || direct[0].title != "S3" || direct[1].title != "S1" || direct[2].title != "S2" {
			t.Fatalf("direct subtask order not preserved: %+v", direct)
		}
		grand := childTitlesInOrder(t, project.ID, direct[0].id)
		if len(grand) != 2 || grand[0].title != "G2" || grand[1].title != "G1" {
			t.Fatalf("grandchild subtask order not preserved: %+v", grand)
		}
		leaves := childTitlesInOrder(t, project.ID, direct[1].id)
		if len(leaves) != 95 {
			t.Fatalf("expected 95 copied leaves under S1, got %d", len(leaves))
		}
		if gotRev := recordDBRevision(t, project.ID, root.ID); gotRev != rootRevBefore {
			t.Fatalf("subtask copy modified root revision: before=%d after=%d", rootRevBefore, gotRev)
		}

		// Adding one more readable subtask brings total to 101 and must fail before writing anything.
		_, err = createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "task", Title: "Readable-101", OwnerID: s2.ID,
		}, "")
		must(t, err)
		var countBefore int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id, project_id) = ($1, $2)`,
			admin.TenantID, project.ID).Scan(&countBefore))
		var nextBefore int
		must(t, db.QueryRowContext(ctx, `SELECT COALESCE(MAX(next_number), 0) FROM project_record_number_series WHERE (tenant_id, project_id) = ($1, $2)`,
			admin.TenantID, project.ID).Scan(&nextBefore))

		_, err = world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, lin), project.ID, root.ID, workitemmodel.CopyWorkItemInput{IncludeSubtasks: true}, "")
		requireDomainError(t, err, http.StatusBadRequest, "copy_subtask_limit_exceeded")

		var countAfter, nextAfter int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id, project_id) = ($1, $2)`,
			admin.TenantID, project.ID).Scan(&countAfter))
		must(t, db.QueryRowContext(ctx, `SELECT COALESCE(MAX(next_number), 0) FROM project_record_number_series WHERE (tenant_id, project_id) = ($1, $2)`,
			admin.TenantID, project.ID).Scan(&nextAfter))
		if countAfter != countBefore || nextAfter != nextBefore {
			t.Fatalf("101-subtask rejection wrote records or consumed numbers: count %d->%d next %d->%d",
				countBefore, countAfter, nextBefore, nextAfter)
		}
	})

	t.Run("authorization failures, atomic subtask rollback, and archived/deleted sources", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "权限与生命周期复制空间")
		must(t, err)
		adminGroup, err := world.Definition.CreateSpaceUserGroup(ctx, defAdmin, space.ID, identitymodel.CreateTenantPermissionGroupInput{
			Name:      "创建受限组",
			MemberIDs: []string{admin.MemberID},
		})
		must(t, err)
		def := configmodel.ProjectDefinition{
			Types: []configmodel.ProjectWorkItemType{
				{ID: "story", Key: "story", Name: "普通需求"},
				{
					ID: "restricted_story", Key: "restricted_story", Name: "限权需求",
					ActionPolicy: &configmodel.WorkItemActionPolicy{Create: &configmodel.WorkItemActionRule{GroupIDs: []string{adminGroup.ID}}},
				},
				{ID: "task", Key: "task", Name: "普通子任务", IsTask: true},
				{
					ID: "guarded_task", Key: "guarded_task", Name: "限权子任务", IsTask: true,
					ActionPolicy: &configmodel.WorkItemActionPolicy{Create: &configmodel.WorkItemActionRule{GroupIDs: []string{adminGroup.ID}}},
				},
			},
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "权限与生命周期复制项目", SpaceID: space.ID}, def)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, lin.MemberID, "editor")
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, chen.MemberID, "viewer")
		must(t, err)

		story, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "story", Title: "普通源"}, "")
		must(t, err)
		subtask, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "正常子任务", OwnerID: story.ID}, "")
		must(t, err)
		sibling, err := world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, lin), project.ID, subtask.ID, workitemmodel.CopyWorkItemInput{}, "")
		must(t, err)
		if sibling.OwnerID != story.ID {
			t.Fatalf("the copied subtask lost its parent: %+v", sibling.Record)
		}
		_, err = createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "guarded_task", Title: "限权子任务", OwnerID: story.ID}, "")
		must(t, err)
		restricted, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "restricted_story", Title: "不可创建类型"}, "")
		must(t, err)

		// Viewer has no write right.
		_, err = world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, chen), project.ID, story.ID, workitemmodel.CopyWorkItemInput{}, "")
		requireDomainError(t, err, http.StatusForbidden, "project_read_only")

		// Application actor is forbidden on member-only copy.
		scopes := []string{"events:read", "work_items:read", "work_items:write"}
		credential := installAutomationApp(t, world, admin, project, "禁止复制应用", "editor", scopes)
		app := issueReviewSubscriber(t, world.OpenPlatform, credential, scopes)
		_, err = world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, app), project.ID, story.ID, workitemmodel.CopyWorkItemInput{}, "")
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

		// Editor without create right on root type.
		_, err = world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, lin), project.ID, restricted.ID, workitemmodel.CopyWorkItemInput{}, "")
		requireDomainError(t, err, http.StatusForbidden, actionPolicyDenied)

		// Editor without create right on one subtask rolls back the entire transaction.
		var countBefore int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id, project_id) = ($1, $2)`,
			admin.TenantID, project.ID).Scan(&countBefore))
		_, err = world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, lin), project.ID, story.ID, workitemmodel.CopyWorkItemInput{IncludeSubtasks: true}, "")
		requireDomainError(t, err, http.StatusForbidden, actionPolicyDenied)
		var countAfter int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM records WHERE (tenant_id, project_id) = ($1, $2)`,
			admin.TenantID, project.ID).Scan(&countAfter))
		if countAfter != countBefore {
			t.Fatalf("subtask permission failure left partial records: before=%d after=%d", countBefore, countAfter)
		}

		// Archived source (and archived subtask) can be copied into fresh active records; source revision stays unchanged.
		archRoot, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "story", Title: "已归档源"}, "")
		must(t, err)
		archSub, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "task", Title: "已归档子任务", OwnerID: archRoot.ID}, "")
		must(t, err)
		_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archSub.ID, lifecycleFixtureRevision(t, world, admin, project.ID, archSub.ID), true)
		must(t, err)
		_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archRoot.ID, lifecycleFixtureRevision(t, world, admin, project.ID, archRoot.ID), true)
		must(t, err)
		archRevBefore := recordDBRevision(t, project.ID, archRoot.ID)
		copiedArch, err := world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, archRoot.ID, workitemmodel.CopyWorkItemInput{IncludeSubtasks: true}, "")
		must(t, err)
		if copiedArch.ArchivedAt != nil {
			t.Fatalf("copy of archived source must be active, got archivedAt=%v", copiedArch.ArchivedAt)
		}
		archChildren := childTitlesInOrder(t, project.ID, copiedArch.ID)
		if len(archChildren) != 1 || archChildren[0].title != "已归档子任务" {
			t.Fatalf("expected active copy of archived subtask, got %+v", archChildren)
		}
		copiedArchSub, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, archChildren[0].id)
		must(t, err)
		if copiedArchSub.ArchivedAt != nil {
			t.Fatalf("copied subtask of archived source must be active, got archivedAt=%v", copiedArchSub.ArchivedAt)
		}
		if gotRev := recordDBRevision(t, project.ID, archRoot.ID); gotRev != archRevBefore {
			t.Fatalf("copying archived source raised revision: before=%d after=%d", archRevBefore, gotRev)
		}

		// Soft-deleted source returns record_not_found.
		deleted, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "story", Title: "已删除源"}, "")
		must(t, err)
		must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, deleted.ID, lifecycleFixtureRevision(t, world, admin, project.ID, deleted.ID)))
		_, err = world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, admin), project.ID, deleted.ID, workitemmodel.CopyWorkItemInput{}, "")
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	})
}
