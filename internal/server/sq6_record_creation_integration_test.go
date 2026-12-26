package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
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
			InstallationID: credential.Installation.ID, Enabled: true,
			Trigger: automationmodel.AutomationTrigger{EventType: "work_item.created", TypeID: "story"},
			Action:  automationmodel.AutomationAction{Kind: "set_fields", Values: map[string]json.RawMessage{"auto_flag": json.RawMessage(`true`)}},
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
		if len(history.Items) != 2 || history.Items[0].Type != "work_item.roles_changed" || history.Items[1].Type != "work_item.created" {
			t.Fatalf("expected only the events of a creation with roles in copy history, got %+v", history.Items)
		}
		drainAutomation(t, ctx, world)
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
		runWorld := func(t *testing.T, withHidden bool) (workitemmodel.CopyWorkItemResult, []string, string, configmodel.ProjectDefinition) {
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
					{ID: "secret_field", Key: "secret_field", Name: "隐藏字段", Kind: "member"},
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
				_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, zhou.MemberID, "editor")
				must(t, err)
				values["secret_field"] = json.RawMessage(`"zhou"`)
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
				// The departed member in the hidden field would surface a leak in droppedFieldIds.
				must(t, world.Definition.RemoveProjectMember(ctx, defAdmin, project.ID, zhou.MemberID))
			}

			copied, err := world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, lin), project.ID, source.ID, workitemmodel.CopyWorkItemInput{IncludeSubtasks: true}, "")
			must(t, err)
			children := childTitlesInOrder(t, project.ID, copied.ID)
			titles := make([]string, len(children))
			for i, child := range children {
				titles[i] = child.title
			}
			return copied, titles, space.ID, def
		}

		withHidden, withChildren, hiddenSpaceID, hiddenDef := runWorld(t, true)
		withoutHidden, withoutChildren, _, _ := runWorld(t, false)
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
		strict, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "隐藏必填项目", SpaceID: hiddenSpaceID}, hiddenDef)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, strict.ID, lin.MemberID, "editor")
		must(t, err)
		strictSource, err := createAPITestRecord(t, world.WorkItems, ctx, admin, strict.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: "源需求", Values: map[string]json.RawMessage{"secret_field": json.RawMessage(`"lin"`)},
		}, "")
		must(t, err)
		_, err = world.WorkItems.CopyWorkItem(ctx, workItemActorForAPITest(t, lin), strict.ID, strictSource.ID, workitemmodel.CopyWorkItemInput{}, "")
		requireFieldError(t, err, "required_field")
	})

	t.Run("dropped values for removed field, attachment, and departed member", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "失效配置复制空间")
		must(t, err)
		adminGroup, err := world.Definition.CreateSpaceUserGroup(ctx, defAdmin, space.ID, identitymodel.CreateTenantPermissionGroupInput{
			Name:      "管理员私有组",
			MemberIDs: []string{admin.MemberID},
		})
		must(t, err)
		def := configmodel.ProjectDefinition{
			Fields: []configmodel.ProjectField{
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
			AssigneeIDs: []string{lin.MemberID},
			Values: map[string]json.RawMessage{
				"owner_member":   json.RawMessage(`"zhou"`),
				"watchers":       json.RawMessage(`["lin","zhou"]`),
				"legacy_field":   json.RawMessage(`"retired"`),
				"secret_removed": json.RawMessage(`"classified"`),
				"docs":           attachmentFieldValue(t, uploaded.ID),
			},
		}, "")
		must(t, err)

		must(t, world.Definition.RemoveProjectMember(ctx, defAdmin, project.ID, zhou.MemberID))
		def.Fields = []configmodel.ProjectField{def.Fields[0], def.Fields[1], def.Fields[4]}
		def.Types[0].FieldBindings = []configmodel.ProjectFieldBinding{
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
		if compactJSON(t, copied.Values["watchers"]) != `["lin"]` {
			t.Fatalf("surviving multi-value items mismatch: watchers=%s", copied.Values["watchers"])
		}
		for _, dropped := range []string{"owner_member", "legacy_field", "secret_removed", "docs"} {
			if _, exists := copied.Values[dropped]; exists {
				t.Fatalf("dropped field %s should be absent from copy values: %s", dropped, copied.Values[dropped])
			}
		}
		wantDropped := []string{"docs", "legacy_field", "owner_member", "watchers"}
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
				{ID: "legacy", Key: "legacy", Name: "旧字段", Kind: "text"},
			},
			Types: []configmodel.ProjectWorkItemType{{
				ID: "story", Key: "story", Name: "需求", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "legacy"}},
			}},
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "复制幂等项目", SpaceID: space.ID}, def)
		must(t, err)
		firstSrc, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: "源一", Values: map[string]json.RawMessage{"legacy": json.RawMessage(`"retired"`)},
		}, "")
		must(t, err)
		secondSrc, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: "源二",
		}, "")
		must(t, err)
		def.Fields, def.Types[0].FieldBindings = nil, nil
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

func TestRecordPresetsOnPostgres(t *testing.T) {
	db := pgfixture.Open(t, t.Context())
	store := attachmentfixture.Open(t, nil)
	world := projectfixture.New(db, workitemdata.WithFileStore(store))
	ctx := t.Context()
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	lin := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	zhou := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	chen := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	fang := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	defAdmin := definitionActorForAPITest(t, admin)

	compactJSON := func(t *testing.T, raw json.RawMessage) string {
		t.Helper()
		var buf bytes.Buffer
		must(t, json.Compact(&buf, raw))
		return buf.String()
	}

	t.Run("both creation forms, unsupported kinds, listing, audit events, and type removal", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "预设基础空间")
		must(t, err)
		adminGroup, err := world.Definition.CreateSpaceUserGroup(ctx, defAdmin, space.ID, identitymodel.CreateTenantPermissionGroupInput{
			Name:      "预设管理员组",
			MemberIDs: []string{admin.MemberID},
		})
		must(t, err)
		def := configmodel.ProjectDefinition{
			Fields: []configmodel.ProjectField{
				{ID: "req_note", Key: "req_note", Name: "必填备注", Kind: "text"},
				{
					ID: "priority", Key: "priority", Name: "优先级", Kind: "select",
					Options: []configmodel.Option{
						{ID: "p_parent", Label: "分组"},
						{ID: "p1", Label: "P1", ParentID: "p_parent"},
						{ID: "p2", Label: "P2"},
						{ID: "p_off", Label: "停用", Disabled: true},
					},
				},
				{ID: "points", Key: "points", Name: "点数", Kind: "number"},
				{ID: "docs", Key: "docs", Name: "附件", Kind: "attachment"},
				{
					ID: "doubled", Key: "doubled", Name: "公式字段", Kind: "formula",
					Formula: &configmodel.FormulaDefinition{
						ResultKind: "number",
						Expression: configmodel.FormulaExpression{Op: "field", FieldID: "points"},
					},
				},
				{ID: "secret_note", Key: "secret_note", Name: "隐藏备注", Kind: "text"},
			},
			Types: []configmodel.ProjectWorkItemType{
				{
					ID: "story", Key: "story", Name: "需求",
					FieldBindings: []configmodel.ProjectFieldBinding{
						{FieldID: "req_note", Required: true},
						{FieldID: "priority"},
						{FieldID: "points", DefaultValue: json.RawMessage(`5`)},
						{FieldID: "docs"},
						{FieldID: "doubled"},
						{FieldID: "secret_note", ReadGroupIDs: []string{adminGroup.ID}, WriteGroupIDs: []string{adminGroup.ID}},
					},
				},
				{ID: "bug", Key: "bug", Name: "缺陷"},
				{ID: "secret_type", Key: "secret_type", Name: "隐藏类型", ReadGroupIDs: []string{adminGroup.ID}},
				{ID: "temp_type", Key: "temp_type", Name: "待删类型"},
			},
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "预设基础项目", SpaceID: space.ID}, def)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, lin.MemberID, "editor")
		must(t, err)

		// Direct creation succeeds without required fields, while rejecting unsupported kinds and invalid options.
		direct, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID:      "story",
			Name:        "beta preset",
			Description: "用于发布检查",
			Title:       "发布需求",
			Values: map[string]json.RawMessage{
				"priority": json.RawMessage(`"p1"`),
				"points":   json.RawMessage(`8`),
			},
		})
		must(t, err)
		if direct.Revision != 1 || direct.CreatedBy != lin.MemberID || direct.Title != "发布需求" ||
			compactJSON(t, direct.Values["priority"]) != `"p1"` || compactJSON(t, direct.Values["points"]) != `8` {
			t.Fatalf("unexpected direct preset: %+v", direct)
		}

		// Attachment, formula, parent option, disabled option, and unknown field are refused.
		uploaded := uploadAPITestAttachment(t, db, store, world, admin, project.ID, "spec.txt", []byte("preset-file"))
		_, err = world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "含附件", Values: map[string]json.RawMessage{"docs": attachmentFieldValue(t, uploaded.ID)},
		})
		requireDomainError(t, err, http.StatusBadRequest, "preset_field_unsupported")
		_, err = world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "含公式", Values: map[string]json.RawMessage{"doubled": json.RawMessage(`10`)},
		})
		requireDomainError(t, err, http.StatusBadRequest, "formula_field_read_only")
		_, err = world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "含父选项", Values: map[string]json.RawMessage{"priority": json.RawMessage(`"p_parent"`)},
		})
		requireDomainError(t, err, http.StatusBadRequest, "field_option_has_children")
		_, err = world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "含停用选项", Values: map[string]json.RawMessage{"priority": json.RawMessage(`"p_off"`)},
		})
		requireDomainError(t, err, http.StatusBadRequest, "field_option_disabled")
		_, err = world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "未知字段", Values: map[string]json.RawMessage{"no_such": json.RawMessage(`"x"`)},
		})
		requireDomainError(t, err, http.StatusBadRequest, "unknown_field")

		// Source-record creation mirrors copyRecord for this caller: keeps visible writable values, drops attachment/formula/hidden.
		source, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story",
			Title:  "源需求标题",
			Values: map[string]json.RawMessage{
				"req_note":    json.RawMessage(`"来自源项"`),
				"priority":    json.RawMessage(`"p2"`),
				"points":      json.RawMessage(`13`),
				"docs":        attachmentFieldValue(t, uploaded.ID),
				"secret_note": json.RawMessage(`"机密内容"`),
			},
		}, "")
		must(t, err)
		fromSource, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			SourceRecordID: source.ID,
			Name:           "Alpha Preset",
			Description:    "从源工作项生成",
		})
		must(t, err)
		if fromSource.TypeID != "story" || fromSource.Title != "源需求标题" ||
			compactJSON(t, fromSource.Values["req_note"]) != `"来自源项"` ||
			compactJSON(t, fromSource.Values["priority"]) != `"p2"` ||
			compactJSON(t, fromSource.Values["points"]) != `13` {
			t.Fatalf("unexpected preset from source: %+v", fromSource)
		}
		for _, omitted := range []string{"docs", "doubled", "secret_note"} {
			if _, exists := fromSource.Values[omitted]; exists {
				t.Fatalf("field %s must be omitted from source-created preset: %v", omitted, fromSource.Values)
			}
		}

		// Hidden-type preset is visible to admin but excluded from lin's list, filtered list, and get.
		secretPreset, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "secret_type", Name: "Gamma Secret",
		})
		must(t, err)
		bugPreset, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "bug", Name: "Delta Bug",
		})
		must(t, err)
		tempPreset, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "temp_type", Name: "Temp Preset",
		})
		must(t, err)

		// List orders by case-insensitive name, paginates, filters by typeId, and hides unreadable types.
		page1, err := world.WorkItemProjects.ListRecordPresets(ctx, workItemActorForAPITest(t, lin), project.ID, workitemquery.RecordPresetListQuery{Limit: 2})
		must(t, err)
		if len(page1.Items) != 2 || page1.Items[0].Name != "Alpha Preset" || page1.Items[1].Name != "beta preset" || page1.NextCursor == "" {
			t.Fatalf("unexpected page 1 for lin: %+v", page1)
		}
		page2, err := world.WorkItemProjects.ListRecordPresets(ctx, workItemActorForAPITest(t, lin), project.ID, workitemquery.RecordPresetListQuery{Limit: 2, Cursor: page1.NextCursor})
		must(t, err)
		if len(page2.Items) != 2 || page2.Items[0].Name != "Delta Bug" || page2.Items[1].Name != "Temp Preset" || page2.NextCursor != "" {
			t.Fatalf("unexpected page 2 for lin: %+v", page2)
		}
		bugOnly, err := world.WorkItemProjects.ListRecordPresets(ctx, workItemActorForAPITest(t, lin), project.ID, workitemquery.RecordPresetListQuery{TypeID: "bug"})
		must(t, err)
		if len(bugOnly.Items) != 1 || bugOnly.Items[0].ID != bugPreset.ID {
			t.Fatalf("unexpected bug-filtered list: %+v", bugOnly)
		}
		secretFiltered, err := world.WorkItemProjects.ListRecordPresets(ctx, workItemActorForAPITest(t, lin), project.ID, workitemquery.RecordPresetListQuery{TypeID: "secret_type"})
		must(t, err)
		if len(secretFiltered.Items) != 0 {
			t.Fatalf("unreadable typeId filter must return empty list: %+v", secretFiltered.Items)
		}
		_, err = world.WorkItemProjects.GetRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, secretPreset.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_preset_not_found")
		adminList, err := world.WorkItemProjects.ListRecordPresets(ctx, workItemActorForAPITest(t, admin), project.ID, workitemquery.RecordPresetListQuery{})
		must(t, err)
		if len(adminList.Items) != 5 {
			t.Fatalf("admin should see all 5 presets, got %d", len(adminList.Items))
		}

		// Cursor pagination handles equal prefixes, case collisions across types, accents, and 100-rune CJK names.
		longCJKName := strings.Repeat("预", 100)
		for _, spec := range []struct{ typeID, name string }{
			{"story", "cafe"},
			{"bug", "Cafe"},
			{"story", "cafe 2"},
			{"story", "café"},
			{"story", longCJKName},
		} {
			_, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
				TypeID: spec.typeID, Name: spec.name,
			})
			must(t, err)
		}
		var seenIDs []string
		var seenNames []string
		cursor := ""
		for {
			p, err := world.WorkItemProjects.ListRecordPresets(ctx, workItemActorForAPITest(t, lin), project.ID, workitemquery.RecordPresetListQuery{Limit: 2, Cursor: cursor})
			must(t, err)
			for _, item := range p.Items {
				if slices.Contains(seenIDs, item.ID) {
					t.Fatalf("duplicate preset %s across cursor pages", item.ID)
				}
				seenIDs = append(seenIDs, item.ID)
				seenNames = append(seenNames, item.Name)
			}
			if p.NextCursor == "" {
				break
			}
			cursor = p.NextCursor
		}
		if len(seenIDs) != 9 || !slices.Contains(seenNames, longCJKName) || !slices.Contains(seenNames, "café") {
			t.Fatalf("expected 9 paginated presets including accented and 100-rune CJK names, got %d: %v", len(seenIDs), seenNames)
		}

		// Audit events are recorded internally with customer_visible = false (no public webhook).
		newName := "Delta Bug Renamed"
		bugPreset, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, bugPreset.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: bugPreset.Revision, Name: &newName,
		})
		must(t, err)
		must(t, world.WorkItems.DeleteRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, bugPreset.ID, bugPreset.Revision))
		var createdAudit, updatedAudit, deletedAudit, customerVisible int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM audit_events WHERE (tenant_id, project_id, resource_type, resource_id, event_type) = ($1, $2, 'record_preset', $3, 'project.record_preset_created')),
			(SELECT count(*) FROM audit_events WHERE (tenant_id, project_id, resource_type, resource_id, event_type) = ($1, $2, 'record_preset', $3, 'project.record_preset_updated')),
			(SELECT count(*) FROM audit_events WHERE (tenant_id, project_id, resource_type, resource_id, event_type) = ($1, $2, 'record_preset', $3, 'project.record_preset_deleted')),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id) = ($1, $2) AND event_type LIKE 'project.record_preset_%' AND customer_visible)`,
			admin.TenantID, project.ID, bugPreset.ID).Scan(&createdAudit, &updatedAudit, &deletedAudit, &customerVisible))
		if createdAudit != 1 || updatedAudit != 1 || deletedAudit != 1 || customerVisible != 0 {
			t.Fatalf("unexpected preset audit/outbox counts: created=%d updated=%d deleted=%d customerVisible=%d",
				createdAudit, updatedAudit, deletedAudit, customerVisible)
		}

		// Publication must remove presets before the type ID can be reused.
		def.Types = def.Types[:3]
		_, err = publishAPITestDefinition(ctx, world.Definition, defAdmin, project.ID, def)
		must(t, err)
		var remainingTemp int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_presets WHERE (tenant_id, project_id, id) = ($1, $2, $3::uuid)`,
			admin.TenantID, project.ID, tempPreset.ID).Scan(&remainingTemp))
		if remainingTemp != 0 {
			t.Fatalf("expected temp_type preset to be removed, still found %d", remainingTemp)
		}
	})

	t.Run("restricted member with hidden field on read, update, and createRecord", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "预设隐藏字段空间")
		must(t, err)
		adminGroup, err := world.Definition.CreateSpaceUserGroup(ctx, defAdmin, space.ID, identitymodel.CreateTenantPermissionGroupInput{
			Name:      "隐藏字段管理员组",
			MemberIDs: []string{admin.MemberID},
		})
		must(t, err)
		def := configmodel.ProjectDefinition{
			Fields: []configmodel.ProjectField{
				{ID: "public_note", Key: "public_note", Name: "公开备注", Kind: "text"},
				{ID: "extra_note", Key: "extra_note", Name: "附加备注", Kind: "text"},
				{ID: "secret_field", Key: "secret_field", Name: "隐藏字段", Kind: "text"},
				{ID: "write_open_hidden", Key: "write_open_hidden", Name: "仅读受限字段", Kind: "text"},
			},
			Types: []configmodel.ProjectWorkItemType{{
				ID: "story", Key: "story", Name: "需求",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "public_note"},
					{FieldID: "extra_note"},
					{FieldID: "secret_field", ReadGroupIDs: []string{adminGroup.ID}, WriteGroupIDs: []string{adminGroup.ID}},
					// Open WriteGroupIDs with restricted ReadGroupIDs must still be omitted for lin.
					{FieldID: "write_open_hidden", ReadGroupIDs: []string{adminGroup.ID}},
				},
			}},
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "预设隐藏字段项目", SpaceID: space.ID}, def)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, lin.MemberID, "editor")
		must(t, err)

		// lin creates the preset; admin later enriches it with hidden fields.
		preset, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story",
			Name:   "共享预设",
			Title:  "预设默认标题",
			Values: map[string]json.RawMessage{
				"public_note": json.RawMessage(`"v1"`),
				"extra_note":  json.RawMessage(`"to-remove"`),
			},
		})
		must(t, err)
		adminValues := map[string]json.RawMessage{
			"public_note":       json.RawMessage(`"v1"`),
			"extra_note":        json.RawMessage(`"to-remove"`),
			"secret_field":      json.RawMessage(`"top-secret"`),
			"write_open_hidden": json.RawMessage(`"blind-write-secret"`),
		}
		preset, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, admin), project.ID, preset.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: preset.Revision,
			Values:   adminValues,
		})
		must(t, err)

		// Read: lin sees readable values only, with no hint of either hidden field.
		gotLin, err := world.WorkItemProjects.GetRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, preset.ID)
		must(t, err)
		if _, leaked := gotLin.Values["secret_field"]; leaked {
			t.Fatalf("hidden field leaked on get: %+v", gotLin.Values)
		}
		if _, leaked := gotLin.Values["write_open_hidden"]; leaked || compactJSON(t, gotLin.Values["public_note"]) != `"v1"` {
			t.Fatalf("read-restricted field leaked on get: %+v", gotLin.Values)
		}

		// Update: submitting hidden fields is refused; replacing readable values preserves both hidden fields and drops extra_note.
		badValues := map[string]json.RawMessage{"secret_field": json.RawMessage(`"tamper"`)}
		_, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, preset.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: gotLin.Revision, Values: badValues,
		})
		requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")

		linReplacement := map[string]json.RawMessage{"public_note": json.RawMessage(`"v2"`)}
		updatedLin, err := world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, preset.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: gotLin.Revision, Values: linReplacement,
		})
		must(t, err)
		if _, leaked := updatedLin.Values["secret_field"]; leaked || compactJSON(t, updatedLin.Values["public_note"]) != `"v2"` {
			t.Fatalf("unexpected restricted update response: %+v", updatedLin.Values)
		}
		if _, leaked := updatedLin.Values["write_open_hidden"]; leaked {
			t.Fatalf("read-restricted field leaked on restricted update response: %+v", updatedLin.Values)
		}
		if _, stillThere := updatedLin.Values["extra_note"]; stillThere {
			t.Fatalf("omitted readable field should be replaced: %+v", updatedLin.Values)
		}
		gotAdmin, err := world.WorkItemProjects.GetRecordPreset(ctx, workItemActorForAPITest(t, admin), project.ID, preset.ID)
		must(t, err)
		if compactJSON(t, gotAdmin.Values["secret_field"]) != `"top-secret"` ||
			compactJSON(t, gotAdmin.Values["write_open_hidden"]) != `"blind-write-secret"` ||
			compactJSON(t, gotAdmin.Values["public_note"]) != `"v2"` {
			t.Fatalf("hidden fields were not preserved across restricted update: %+v", gotAdmin.Values)
		}

		// Use: creating an item with the preset as lin applies public_note and leaves both hidden fields unset in record and history.
		createdByLin, err := createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:   "story",
			PresetID: preset.ID,
		}, "")
		must(t, err)
		adminView, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, createdByLin.ID)
		must(t, err)
		if adminView.Title != "预设默认标题" || compactJSON(t, adminView.Values["public_note"]) != `"v2"` {
			t.Fatalf("unexpected record created from preset by lin: %+v", adminView)
		}
		for _, hiddenID := range []string{"secret_field", "write_open_hidden"} {
			if _, set := adminView.Values[hiddenID]; set {
				t.Fatalf("restricted caller must not copy hidden preset field %s on createRecord: %+v", hiddenID, adminView.Values)
			}
		}
		history, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, admin), project.ID, createdByLin.ID, workitemmodel.RecordPageQuery{})
		must(t, err)
		for _, entry := range history.Items {
			for _, change := range entry.Changes {
				if change.FieldID == "secret_field" || change.FieldID == "write_open_hidden" {
					t.Fatalf("hidden preset field %s must not appear in created record history: %+v", change.FieldID, entry)
				}
			}
		}
	})

	t.Run("duplicate name, 200 limit, stale revision, and creator vs editor vs admin rights", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "预设权限与上限空间")
		must(t, err)
		adminGroup, err := world.Definition.CreateSpaceUserGroup(ctx, defAdmin, space.ID, identitymodel.CreateTenantPermissionGroupInput{
			Name:      "仅管理员创建组",
			MemberIDs: []string{admin.MemberID},
		})
		must(t, err)
		def := configmodel.ProjectDefinition{
			Types: []configmodel.ProjectWorkItemType{
				{ID: "story", Key: "story", Name: "需求"},
				{ID: "bug", Key: "bug", Name: "缺陷"},
				{
					ID: "restricted_story", Key: "restricted_story", Name: "限权需求",
					ActionPolicy: &configmodel.WorkItemActionPolicy{Create: &configmodel.WorkItemActionRule{GroupIDs: []string{adminGroup.ID}}},
				},
			},
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "预设权限与上限项目", SpaceID: space.ID}, def)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, lin.MemberID, "editor")
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, zhou.MemberID, "editor")
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, fang.MemberID, "editor")
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, chen.MemberID, "viewer")
		must(t, err)

		// Duplicate name is case-insensitive within one type, allowed on a different type.
		first, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "Sprint Ready",
		})
		must(t, err)
		_, err = world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, zhou), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "sprint ready",
		})
		requireDomainError(t, err, http.StatusConflict, "record_preset_name_exists")
		sameNameOtherType, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, zhou), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "bug", Name: "sprint ready",
		})
		must(t, err)
		secondStory, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "Another Story",
		})
		must(t, err)
		clashName := "SPRINT READY"
		_, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, secondStory.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: secondStory.Revision, Name: &clashName,
		})
		requireDomainError(t, err, http.StatusConflict, "record_preset_name_exists")

		// Another editor cannot update or delete lin's preset; viewer cannot write; fang cannot create restricted type.
		renameByZhou := "Hijack"
		_, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, zhou), project.ID, first.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: first.Revision, Name: &renameByZhou,
		})
		requireDomainError(t, err, http.StatusForbidden, "record_preset_forbidden")
		err = world.WorkItems.DeleteRecordPreset(ctx, workItemActorForAPITest(t, zhou), project.ID, first.ID, first.Revision)
		requireDomainError(t, err, http.StatusForbidden, "record_preset_forbidden")

		_, err = world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, chen), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "Viewer Preset",
		})
		requireDomainError(t, err, http.StatusForbidden, "project_read_only")
		_, err = world.WorkItemProjects.GetRecordPreset(ctx, workItemActorForAPITest(t, chen), project.ID, first.ID)
		must(t, err)

		_, err = world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, fang), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "restricted_story", Name: "No Create Right",
		})
		requireDomainError(t, err, http.StatusForbidden, actionPolicyDenied)

		// Application actor is refused on presets and on createRecord with presetId.
		scopes := []string{"events:read", "work_items:read", "work_items:write"}
		credential := installAutomationApp(t, world, admin, project, "预设禁止应用", "editor", scopes)
		app := issueReviewSubscriber(t, world.OpenPlatform, credential, scopes)
		_, err = world.WorkItemProjects.ListRecordPresets(ctx, workItemActorForAPITest(t, app), project.ID, workitemquery.RecordPresetListQuery{})
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
		_, err = createAPITestRecord(t, world.WorkItems, ctx, app, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: "应用使用预设", PresetID: first.ID,
		}, "")
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

		// Admin can update and delete another member's preset; stale revision returns 409 stale_revision.
		renameByAdmin := "Sprint Ready Updated"
		updated, err := world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, admin), project.ID, first.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: first.Revision, Name: &renameByAdmin,
		})
		must(t, err)
		if updated.Revision != 2 {
			t.Fatalf("expected revision 2, got %d", updated.Revision)
		}
		staleName := "Stale Attempt"
		_, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, first.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: 1, Name: &staleName,
		})
		requireDomainError(t, err, http.StatusConflict, "stale_revision")
		err = world.WorkItems.DeleteRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, first.ID, 1)
		requireDomainError(t, err, http.StatusConflict, "stale_revision")
		must(t, world.WorkItems.DeleteRecordPreset(ctx, workItemActorForAPITest(t, admin), project.ID, sameNameOtherType.ID, sameNameOtherType.Revision))

		// Fill the project up to 200 presets and verify the 201st is rejected.
		var currentCount int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_presets WHERE (tenant_id, project_id) = ($1, $2)`,
			admin.TenantID, project.ID).Scan(&currentCount))
		for i := currentCount; i < workitemmodel.MaxRecordPresetsPerProject; i++ {
			id, err := platformid.NewString()
			must(t, err)
			_, err = db.ExecContext(ctx, `INSERT INTO record_presets (
				tenant_id, project_id, id, type_id, name, description, title, attributes, revision, created_by_member_id
			) VALUES ($1, $2, $3::uuid, 'bug', $4, '', '', '{}'::jsonb, 1, $5)`,
				admin.TenantID, project.ID, id, fmt.Sprintf("Bulk Preset %03d", i), admin.MemberID)
			must(t, err)
		}
		_, err = world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "bug", Name: "Preset 201",
		})
		requireDomainError(t, err, http.StatusConflict, "record_preset_limit_exceeded")
	})

	t.Run("createRecord with preset: precedence, defaults, stale config, required check, immutability, and idempotency", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "预设创建工作项空间")
		must(t, err)
		def := configmodel.ProjectDefinition{
			Fields: []configmodel.ProjectField{
				{ID: "req_summary", Key: "req_summary", Name: "必填摘要", Kind: "text"},
				{
					ID: "severity", Key: "severity", Name: "严重程度", Kind: "select",
					Options: []configmodel.Option{
						{ID: "sev_high", Label: "高"},
						{ID: "sev_mid", Label: "中"},
						{ID: "sev_low", Label: "低"},
					},
				},
				{ID: "points", Key: "points", Name: "点数", Kind: "number"},
				{ID: "legacy_field", Key: "legacy_field", Name: "旧字段", Kind: "text"},
				{ID: "owner_member", Key: "owner_member", Name: "负责人", Kind: "member"},
				{ID: "evolving_field", Key: "evolving_field", Name: "演变字段", Kind: "text"},
			},
			Types: []configmodel.ProjectWorkItemType{
				{
					ID: "story", Key: "story", Name: "需求",
					FieldBindings: []configmodel.ProjectFieldBinding{
						{FieldID: "req_summary", Required: true},
						{FieldID: "severity", DefaultValue: json.RawMessage(`"sev_mid"`)},
						{FieldID: "points", DefaultValue: json.RawMessage(`3`)},
						{FieldID: "legacy_field"},
						{FieldID: "owner_member"},
						{FieldID: "evolving_field"},
					},
				},
				{ID: "bug", Key: "bug", Name: "缺陷"},
			},
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "预设创建工作项项目", SpaceID: space.ID}, def)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, lin.MemberID, "editor")
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, zhou.MemberID, "editor")
		must(t, err)

		preset, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story",
			Name:   "标准需求预设",
			Title:  "预设标题",
			Values: map[string]json.RawMessage{
				"severity":       json.RawMessage(`"sev_high"`),
				"legacy_field":   json.RawMessage(`"old-val"`),
				"owner_member":   json.RawMessage(`"zhou"`),
				"evolving_field": json.RawMessage(`"not-a-number"`),
			},
		})
		must(t, err)
		bugPreset, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "bug", Name: "缺陷预设", Title: "缺陷标题",
		})
		must(t, err)

		// Explicit whitespace title is refused instead of silently falling back to preset title.
		_, err = createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:   "story",
			Title:    "   ",
			PresetID: preset.ID,
			Values:   map[string]json.RawMessage{"req_summary": json.RawMessage(`"ok"`)},
		}, "")
		requireDomainError(t, err, http.StatusBadRequest, "invalid_title")

		// Required field still missing fails with required_field even when preset is supplied.
		_, err = createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:   "story",
			PresetID: preset.ID,
		}, "")
		requireFieldError(t, err, "required_field", "req_summary")

		// Request wins over preset, explicit null leaves optional fields empty instead of taking preset or type defaults.
		firstItem, err := createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:   "story",
			Title:    "请求覆盖标题",
			PresetID: preset.ID,
			Values: map[string]json.RawMessage{
				"req_summary":    json.RawMessage(`"已填写"`),
				"evolving_field": json.RawMessage(`null`),
			},
		}, "preset-create-idem-1")
		must(t, err)
		if firstItem.Title != "请求覆盖标题" ||
			compactJSON(t, firstItem.Values["req_summary"]) != `"已填写"` ||
			compactJSON(t, firstItem.Values["severity"]) != `"sev_high"` ||
			compactJSON(t, firstItem.Values["points"]) != `3` ||
			compactJSON(t, firstItem.Values["legacy_field"]) != `"old-val"` ||
			compactJSON(t, firstItem.Values["owner_member"]) != `"zhou"` {
			t.Fatalf("unexpected record created with preset: %+v", firstItem)
		}
		if _, exists := firstItem.Values["evolving_field"]; exists {
			t.Fatalf("explicit null in request must override preset value: %+v", firstItem.Values)
		}
		clearedDefault, err := createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:   "story",
			PresetID: preset.ID,
			Values: map[string]json.RawMessage{
				"req_summary":    json.RawMessage(`"留空验证"`),
				"severity":       json.RawMessage(`null`),
				"points":         json.RawMessage(`null`),
				"evolving_field": json.RawMessage(`null`),
			},
		}, "")
		must(t, err)
		for _, emptyID := range []string{"severity", "points", "evolving_field"} {
			if _, exists := clearedDefault.Values[emptyID]; exists {
				t.Fatalf("explicit null must keep %s empty instead of applying preset or default: %+v", emptyID, clearedDefault.Values)
			}
		}

		// Wrong preset type and unknown preset both return 400.
		_, err = createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: "类型不匹配", PresetID: bugPreset.ID,
			Values: map[string]json.RawMessage{"req_summary": json.RawMessage(`"ok"`)},
		}, "")
		requireDomainError(t, err, http.StatusBadRequest, "record_preset_type_mismatch")
		missingID, err := platformid.NewString()
		must(t, err)
		_, err = createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: "不存在的预设", PresetID: missingID,
			Values: map[string]json.RawMessage{"req_summary": json.RawMessage(`"ok"`)},
		}, "")
		requireDomainError(t, err, http.StatusBadRequest, "record_preset_not_found")

		// Disable sev_high, remove legacy_field, depart zhou, and change evolving_field kind from text to number.
		must(t, world.Definition.RemoveProjectMember(ctx, defAdmin, project.ID, zhou.MemberID))
		def.Fields[1].Options[0].Disabled = true
		def.Fields[5].Kind = "number"
		def.Fields = []configmodel.ProjectField{def.Fields[0], def.Fields[1], def.Fields[2], def.Fields[4], def.Fields[5]}
		def.Types[0].FieldBindings = []configmodel.ProjectFieldBinding{
			def.Types[0].FieldBindings[0],
			def.Types[0].FieldBindings[1],
			def.Types[0].FieldBindings[2],
			def.Types[0].FieldBindings[4],
			def.Types[0].FieldBindings[5],
		}
		_, err = publishAPITestDefinition(ctx, world.Definition, defAdmin, project.ID, def)
		must(t, err)

		// Aged preset stays readable, and createRecord drops disabled option, removed field, departed member, and incompatible kind.
		agedRead, err := world.WorkItemProjects.GetRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, preset.ID)
		must(t, err)
		if agedRead.ID != preset.ID {
			t.Fatalf("aged preset became unreadable: %+v", agedRead)
		}
		afterSchemaChange, err := createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:   "story",
			PresetID: preset.ID,
			Values: map[string]json.RawMessage{
				"req_summary": json.RawMessage(`"变更后创建"`),
				"points":      json.RawMessage(`21`),
			},
		}, "")
		must(t, err)
		if afterSchemaChange.Title != "预设标题" ||
			compactJSON(t, afterSchemaChange.Values["severity"]) != `"sev_mid"` ||
			compactJSON(t, afterSchemaChange.Values["points"]) != `21` {
			t.Fatalf("unexpected record after disabling option and removing field: %+v", afterSchemaChange)
		}
		for _, droppedID := range []string{"legacy_field", "owner_member", "evolving_field"} {
			if _, exists := afterSchemaChange.Values[droppedID]; exists {
				t.Fatalf("aged preset value %s must not be copied: %+v", droppedID, afterSchemaChange.Values)
			}
		}

		// Updating the preset does not change previously created records, and idempotency replay still returns firstItem.
		newTitle := "修改后的预设标题"
		preset, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, preset.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: preset.Revision, Title: &newTitle,
		})
		must(t, err)
		reloadedFirst, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, lin), project.ID, firstItem.ID)
		must(t, err)
		if reloadedFirst.Title != "请求覆盖标题" || compactJSON(t, reloadedFirst.Values["severity"]) != `"sev_high"` {
			t.Fatalf("preset update altered previously created item: %+v", reloadedFirst)
		}

		replayed, err := createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:   "story",
			Title:    "请求覆盖标题",
			PresetID: preset.ID,
			Values: map[string]json.RawMessage{
				"req_summary":    json.RawMessage(`"已填写"`),
				"evolving_field": json.RawMessage(`null`),
			},
		}, "preset-create-idem-1")
		must(t, err)
		if replayed.ID != firstItem.ID {
			t.Fatalf("expected idempotency replay %s, got %s", firstItem.ID, replayed.ID)
		}
		// Same idempotency key without presetId (or with a different presetId) must conflict.
		_, err = createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story",
			Title:  "请求覆盖标题",
			Values: map[string]json.RawMessage{
				"req_summary":    json.RawMessage(`"已填写"`),
				"evolving_field": json.RawMessage(`null`),
			},
		}, "preset-create-idem-1")
		requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	})

	t.Run("cross-project and cross-tenant isolation", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "预设隔离空间")
		must(t, err)
		def := configmodel.ProjectDefinition{
			Types: []configmodel.ProjectWorkItemType{{ID: "story", Key: "story", Name: "需求"}},
		}
		projectA, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "预设项目A", SpaceID: space.ID}, def)
		must(t, err)
		projectB, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "预设项目B", SpaceID: space.ID}, def)
		must(t, err)

		presetA, err := world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, admin), projectA.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "Project A Preset", Title: "A Title",
		})
		must(t, err)

		// Another project in the same tenant cannot read, modify, delete, or apply projectA's preset.
		_, err = world.WorkItemProjects.GetRecordPreset(ctx, workItemActorForAPITest(t, admin), projectB.ID, presetA.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_preset_not_found")
		otherName := "Cross Project"
		_, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, admin), projectB.ID, presetA.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: presetA.Revision, Name: &otherName,
		})
		requireDomainError(t, err, http.StatusNotFound, "record_preset_not_found")
		err = world.WorkItems.DeleteRecordPreset(ctx, workItemActorForAPITest(t, admin), projectB.ID, presetA.ID, presetA.Revision)
		requireDomainError(t, err, http.StatusNotFound, "record_preset_not_found")
		_, err = createAPITestRecord(t, world.WorkItems, ctx, admin, projectB.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: "跨项目使用", PresetID: presetA.ID,
		}, "")
		requireDomainError(t, err, http.StatusBadRequest, "record_preset_not_found")

		// Another tenant cannot see or use tenant A's preset.
		otherTenant, err := world.Identity.CreateTenant(ctx, identitydata.CreateTenantInput{
			Slug: "preset-other-tenant", Name: "另一预设租户", OwnerEmail: "preset-other@example.test", OwnerName: "Other Owner",
		})
		must(t, err)
		otherAdmin := testworld.Actor{TenantID: otherTenant.TenantID, MemberID: otherTenant.MemberID}
		otherDefAdmin := definitionActorForAPITest(t, otherAdmin)
		otherSpace, err := world.Definition.CreateSpace(ctx, otherDefAdmin, "另一租户空间")
		must(t, err)
		otherProject, err := createDefinedProject(ctx, world.Definition, otherDefAdmin, configmodel.CreateProjectInput{Name: "另一租户项目", SpaceID: otherSpace.ID}, def)
		must(t, err)

		otherList, err := world.WorkItemProjects.ListRecordPresets(ctx, workItemActorForAPITest(t, otherAdmin), otherProject.ID, workitemquery.RecordPresetListQuery{})
		must(t, err)
		if len(otherList.Items) != 0 {
			t.Fatalf("other tenant saw unexpected presets: %+v", otherList.Items)
		}
		_, err = world.WorkItemProjects.GetRecordPreset(ctx, workItemActorForAPITest(t, otherAdmin), otherProject.ID, presetA.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_preset_not_found")
		_, err = createAPITestRecord(t, world.WorkItems, ctx, otherAdmin, otherProject.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: "跨租户使用", PresetID: presetA.ID,
		}, "")
		requireDomainError(t, err, http.StatusBadRequest, "record_preset_not_found")
	})
}
