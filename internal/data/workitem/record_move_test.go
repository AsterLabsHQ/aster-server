package workitem_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld/attachmentfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func requireMoveDomainErr(t *testing.T, err error, status int, code string) {
	t.Helper()
	var domainErr *errs.Error
	if !errors.As(err, &domainErr) || domainErr.Status != status || domainErr.Code != code {
		t.Fatalf("got error %v, want HTTP %d %q", err, status, code)
	}
}

func moveBlockerCodes(blockers []configmodel.ConfigurationIssue) []string {
	codes := make([]string, 0, len(blockers))
	for _, b := range blockers {
		codes = append(codes, b.Code)
	}
	return codes
}

func moveDefActor(sub authz.Subject) definitionbiz.Actor {
	return definitionbiz.Actor{Subject: sub, RequestID: "move-test"}
}

func moveWIActor(sub authz.Subject) workitemmodel.Actor {
	return workitemmodel.Actor{Subject: sub, RequestID: "move-test"}
}

func createMoveProject(t *testing.T, world *projectfixture.World, owner authz.Subject, spaceID, name string,
	def configmodel.ProjectDefinition, series []configmodel.RecordNumberSeries,
) definitionbiz.Project {
	t.Helper()
	ctx := t.Context()
	actor := moveDefActor(owner)
	tpl, err := world.Definition.CreateTemplate(ctx, actor, configmodel.CreateTemplateInput{
		Name: name + "模板", SpaceID: spaceID, DraftOnly: true,
	})
	personalMust(t, err)
	draft, err := world.Definition.TemplateDraft(ctx, actor, tpl.ID)
	personalMust(t, err)
	saved, err := world.Definition.SaveTemplateDraft(ctx, actor, tpl.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision:      draft.DraftRevision,
		Name:               draft.Name,
		Description:        draft.Description,
		Definition:         &def,
		RecordNumberSeries: &series,
	})
	personalMust(t, err)
	release, err := world.Definition.PublishTemplateDraft(ctx, actor, tpl.ID, configmodel.PublishProjectTemplateDraftInput{
		DraftRevision: saved.DraftRevision,
	})
	personalMust(t, err)
	project, err := world.Definition.CreateProject(ctx, actor, configmodel.CreateProjectInput{
		Name:             name,
		SpaceID:          spaceID,
		TemplateID:       release.Template.ID,
		TemplateRevision: release.Template.Revision,
	})
	personalMust(t, err)
	return project
}

func TestRecordMoveCompleteExplicitMappingPermissionsAndConcurrencyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	store := attachmentfixture.Open(t, nil)
	world := projectfixture.New(db, workitemdata.WithFileStore(store))

	owner := personalSub(t, schema.DemoTenantID, schema.DemoMemberID) // producer
	zhou := personalSub(t, schema.DemoTenantID, "zhou")
	chen := personalSub(t, schema.DemoTenantID, "chen")
	lin := personalSub(t, schema.DemoTenantID, "lin")
	fang := personalSub(t, schema.DemoTenantID, "fang")

	space, err := world.Definition.CreateSpace(ctx, moveDefActor(owner), "跨项目移动空间")
	personalMust(t, err)
	adminGroup, err := world.Definition.CreateSpaceUserGroup(ctx, moveDefActor(owner), space.ID, identitymodel.CreateTenantPermissionGroupInput{
		Name: "仅管理员组", MemberIDs: []string{owner.MemberID()},
	})
	personalMust(t, err)

	sourceFlow := configmodel.ProjectWorkflow{
		ID: "src-flow", Key: "src-flow", Name: "源流程", InitialStatusID: "open",
		Statuses: []configmodel.WorkflowStatus{
			{ID: "open", Name: "待处理", Category: "todo"},
			{ID: "doing", Name: "处理中", Category: "in_progress"},
			{ID: "done", Name: "已完成", Category: "done"},
		},
		Transitions: []configmodel.ProjectWorkflowTransition{
			{From: "open", To: "doing"},
			{From: "doing", To: "done"},
			{From: "open", To: "done"},
		},
	}
	targetFlow := configmodel.ProjectWorkflow{
		ID: "dst-flow", Key: "dst-flow", Name: "目标流程", InitialStatusID: "triage",
		Statuses: []configmodel.WorkflowStatus{
			{ID: "triage", Name: "待分拣", Category: "todo"},
			{ID: "working", Name: "处理中", Category: "in_progress"},
			{ID: "closed", Name: "已关闭", Category: "done"},
		},
		Transitions: []configmodel.ProjectWorkflowTransition{
			{From: "triage", To: "working"},
			{From: "working", To: "closed"},
		},
	}

	one := 1
	sourceDef := configmodel.ProjectDefinition{
		Fields: []configmodel.ProjectField{
			{ID: "src_summary", Key: "summary", Name: "摘要", Kind: "text"},
			{ID: "src_only", Key: "src_only", Name: "仅源项目字段", Kind: "text"},
			{
				ID: "src_priority", Key: "priority", Name: "优先级", Kind: "select",
				Options: []configmodel.Option{
					{ID: "grp_p", Label: "分组"},
					{ID: "p1", Label: "高", ParentID: "grp_p"},
					{ID: "p2", Label: "中", ParentID: "grp_p"},
					{ID: "p3", Label: "仅源选项", ParentID: "grp_p"},
				},
			},
			{
				ID: "src_tags", Key: "tags", Name: "标签", Kind: "multi_select",
				Options: []configmodel.Option{
					{ID: "tag_a", Label: "后端"},
					{ID: "tag_b", Label: "前端"},
					{ID: "tag_c", Label: "未匹配"},
				},
			},
			{ID: "src_owner", Key: "extra_owner", Name: "协作者", Kind: "member"},
			{ID: "src_watchers", Key: "extra_watchers", Name: "相关人", Kind: "multi_member"},
			{ID: "src_files", Key: "attachments", Name: "附件", Kind: "attachment"},
			{ID: "src_secret", Key: "secret_note", Name: "内部备注", Kind: "text"},
			{ID: "src_custom", Key: "src_custom", Name: "自定义源字段", Kind: "text"},
		},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "src_dev", Key: "dev", Name: "研发", Multiple: true},
			{ID: "src_qa", Key: "qa", Name: "测试", Multiple: false},
		},
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: "src_story", Key: "story", Name: "需求",
				ActionPolicy: &configmodel.WorkItemActionPolicy{
					Archive: &configmodel.WorkItemActionRule{ProjectEditors: true},
					Update:  &configmodel.WorkItemActionRule{Assignees: true},
				},
				RoleIDs:           []string{"src_dev", "src_qa"},
				WorkflowIDs:       []string{"src-flow"},
				DefaultWorkflowID: "src-flow",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "src_summary"},
					{FieldID: "src_only"},
					{FieldID: "src_priority"},
					{FieldID: "src_tags"},
					{FieldID: "src_owner"},
					{FieldID: "src_watchers"},
					{FieldID: "src_files"},
					{FieldID: "src_secret", ReadGroupIDs: []string{adminGroup.ID}, WriteGroupIDs: []string{adminGroup.ID}},
					{FieldID: "src_custom"},
				},
			},
			{
				ID: "src_task", Key: "task", Name: "子任务", IsTask: true,
				WorkflowIDs: []string{"src-flow"}, DefaultWorkflowID: "src-flow",
			},
			{
				ID: "src_sprint", Key: "sprint", Name: "迭代",
				WorkflowIDs: []string{"src-flow"}, DefaultWorkflowID: "src-flow",
				Sprint: &configmodel.SprintSettings{ItemRelationIDs: []string{"sprint_story"}},
			},
		},
		Relations: []configmodel.Relation{
			{ID: "sprint_story", Name: "包含需求", ReverseName: "所属迭代", SourceTypeID: "src_sprint", TargetTypeID: "src_story", TargetMax: &one},
			{ID: "story_link", Name: "关联", ReverseName: "被关联", SourceTypeID: "src_story", TargetTypeID: "src_story"},
		},
		Workflows: []configmodel.ProjectWorkflow{sourceFlow},
	}

	targetDef := configmodel.ProjectDefinition{
		Fields: []configmodel.ProjectField{
			{ID: "dst_summary", Key: "summary", Name: "摘要", Kind: "text"},
			{
				ID: "dst_priority", Key: "priority", Name: "优先级", Kind: "select",
				Options: []configmodel.Option{
					{ID: "dst_high", Label: "高"},
					{ID: "dst_med", Label: "紧急"},
				},
			},
			{
				ID: "dst_tags", Key: "tags", Name: "标签", Kind: "multi_select",
				Options: []configmodel.Option{
					{ID: "tag_a", Label: "后端服务"},
					{ID: "dst_fe", Label: "前端"},
				},
			},
			{ID: "dst_owner", Key: "extra_owner", Name: "协作者", Kind: "member"},
			{ID: "dst_watchers", Key: "extra_watchers", Name: "相关人", Kind: "multi_member"},
			{ID: "dst_files", Key: "attachments", Name: "附件", Kind: "attachment"},
			{ID: "dst_secret", Key: "secret_note", Name: "内部备注", Kind: "text"},
			{ID: "dst_custom", Key: "dst_custom", Name: "自定义目标字段", Kind: "text"},
			{ID: "dst_required", Key: "dst_required", Name: "必填说明", Kind: "text"},
		},
		Roles: []configmodel.ProjectRoleDefinition{
			{ID: "dst_dev", Key: "dev", Name: "研发", Multiple: true},
			{ID: "dst_qa", Key: "qa", Name: "测试", Multiple: false},
		},
		Types: []configmodel.ProjectWorkItemType{
			{
				ID: "dst_story", Key: "story", Name: "目标需求",
				RoleIDs:           []string{"dst_dev", "dst_qa"},
				WorkflowIDs:       []string{"dst-flow"},
				DefaultWorkflowID: "dst-flow",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "dst_summary"},
					{FieldID: "dst_priority"},
					{FieldID: "dst_tags"},
					{FieldID: "dst_owner"},
					{FieldID: "dst_watchers"},
					{FieldID: "dst_files"},
					{FieldID: "dst_secret"},
					{FieldID: "dst_custom"},
				},
			},
			{
				ID: "dst_strict", Key: "strict_story", Name: "严格需求",
				WorkflowIDs:       []string{"dst-flow"},
				DefaultWorkflowID: "dst-flow",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "dst_summary"},
					{FieldID: "dst_required", Required: true},
				},
			},
			{
				ID: "dst_admin_only", Key: "admin_only", Name: "仅管理员创建",
				ActionPolicy:      &configmodel.WorkItemActionPolicy{Create: &configmodel.WorkItemActionRule{GroupIDs: []string{adminGroup.ID}}},
				WorkflowIDs:       []string{"dst-flow"},
				DefaultWorkflowID: "dst-flow",
				FieldBindings:     []configmodel.ProjectFieldBinding{{FieldID: "dst_summary"}},
			},
			{
				ID: "dst_private", Key: "private", Name: "受限需求",
				ReadGroupIDs: []string{adminGroup.ID},
				WorkflowIDs:  []string{"dst-flow"}, DefaultWorkflowID: "dst-flow",
			},
			{
				ID: "dst_hidden_req", Key: "hidden_req", Name: "含隐藏必填字段",
				WorkflowIDs:       []string{"dst-flow"},
				DefaultWorkflowID: "dst-flow",
				FieldBindings: []configmodel.ProjectFieldBinding{
					{FieldID: "dst_summary"},
					{FieldID: "dst_secret", Required: true, ReadGroupIDs: []string{adminGroup.ID}, WriteGroupIDs: []string{adminGroup.ID}},
				},
			},
		},
		Workflows: []configmodel.ProjectWorkflow{targetFlow},
	}

	sourceProject := createMoveProject(t, world, owner, space.ID, "源项目", sourceDef, []configmodel.RecordNumberSeries{
		{ID: "src-seq", Prefix: "SRC", TypeIDs: []string{"src_story", "src_task", "src_sprint"}},
	})
	targetProject := createMoveProject(t, world, owner, space.ID, "目标项目", targetDef, []configmodel.RecordNumberSeries{
		{ID: "dst-seq", Prefix: "DST", TypeIDs: []string{"dst_story", "dst_strict", "dst_admin_only", "dst_hidden_req", "dst_private"}},
	})

	// Membership setup:
	// - owner: admin in both
	// - zhou: editor in both
	// - chen: editor in source ONLY (dropped on move; cannot read movedTo)
	// - lin: viewer in target ONLY (cannot read movedFrom; read-only in target)
	// - fang: editor in source, viewer in target
	for memberID, role := range map[string]string{
		zhou.MemberID(): "editor",
		chen.MemberID(): "editor",
		fang.MemberID(): "editor",
	} {
		_, err = world.Definition.SetProjectMember(ctx, moveDefActor(owner), sourceProject.ID, memberID, role)
		personalMust(t, err)
	}
	for memberID, role := range map[string]string{
		zhou.MemberID(): "editor",
		lin.MemberID():  "viewer",
		fang.MemberID(): "viewer",
	} {
		_, err = world.Definition.SetProjectMember(ctx, moveDefActor(owner), targetProject.ID, memberID, role)
		personalMust(t, err)
	}

	// 1. Complete move: fields, options (ID + label + dropped), members, roles,
	// comments (in order, silent), attachment (stays behind), relations, work time, plan.
	estimate := 180
	uploaded := attachmentfixture.Upload(t, db, store, world.WorkItems, moveWIActor(owner), sourceProject.ID, "spec.txt", []byte("move attachment"))
	fileValue, err := json.Marshal([]string{uploaded.ID})
	personalMust(t, err)

	peer, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "关联对端",
	}, "")
	personalMust(t, err)

	orig, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID:      "src_story",
		Title:       "完整跨项目移动",
		AssigneeIDs: []string{owner.MemberID(), zhou.MemberID(), chen.MemberID()},
		Schedule:    &workitemmodel.Schedule{StartDate: "2026-04-01", DueDate: "2026-04-10", EstimateMinutes: &estimate},
		RoleAssignments: map[string][]string{
			"src_dev": {owner.MemberID(), zhou.MemberID(), chen.MemberID()},
			"src_qa":  {zhou.MemberID()},
		},
		Values: map[string]json.RawMessage{
			"src_summary":  json.RawMessage(`"保留摘要"`),
			"src_only":     json.RawMessage(`"会被丢弃"`),
			"src_priority": json.RawMessage(`"p1"`),
			"src_tags":     json.RawMessage(`["tag_a","tag_b","tag_c"]`),
			"src_owner":    json.RawMessage(`"chen"`),
			"src_watchers": json.RawMessage(`["zhou","chen"]`),
			"src_files":    fileValue,
			"src_secret":   json.RawMessage(`"机密内容"`),
		},
	}, "")
	personalMust(t, err)

	// Move orig into in_progress so we verify the new item resets to target initial status ("triage").
	doing := "doing"
	orig, err = world.WorkItems.UpdateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, workitembiz.UpdateWorkItemInput{
		Revision: orig.WorkItemRevision,
		Status:   &doing,
	})
	personalMust(t, err)

	// Followers, relation, work time entry, plan draft, and two chronological comments.
	personalMust(t, world.WorkItems.SetRecordFollower(ctx, moveWIActor(zhou), sourceProject.ID, orig.ID, zhou.MemberID(), true))
	personalMust(t, world.WorkItems.SetRecordFollower(ctx, moveWIActor(chen), sourceProject.ID, orig.ID, chen.MemberID(), true))
	_, err = world.WorkItems.CreateLink(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateLinkInput{
		RelationID: "story_link", SourceID: orig.ID, TargetID: peer.ID,
	})
	personalMust(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO work_time_entries (tenant_id, project_id, record_id, id, member_id, work_date, minutes)
		VALUES ($1, $2, $3::uuid, $4::uuid, $5, '2026-04-02', 90)`,
		owner.TenantID(), sourceProject.ID, orig.ID, uuid.Must(uuid.NewV7()).String(), owner.MemberID())
	personalMust(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO record_plan_drafts (tenant_id, project_id, record_id, revision)
		VALUES ($1, $2, $3::uuid, 1)`, owner.TenantID(), sourceProject.ID, orig.ID)
	personalMust(t, err)

	commentUpload := attachmentfixture.Upload(t, db, store, world.WorkItems, moveWIActor(owner), sourceProject.ID, "comment.txt", []byte("thread file"))
	c1, err := world.WorkItems.CreateRecordComment(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, workitembiz.CreateRecordCommentInput{
		Body: "第一条评论", MentionMemberIDs: []string{zhou.MemberID(), chen.MemberID()}, FileIDs: []string{commentUpload.ID},
	}, "")
	personalMust(t, err)
	c2, err := world.WorkItems.CreateRecordComment(ctx, moveWIActor(zhou), sourceProject.ID, orig.ID, workitembiz.CreateRecordCommentInput{
		Body: "第二条评论", ParentCommentID: c1.ID,
	}, "")
	personalMust(t, err)

	moveInput := workitembiz.RecordMoveInput{TargetProjectID: targetProject.ID}
	preview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, moveInput)
	personalMust(t, err)
	if !preview.CanMove || preview.PreviewHash == "" || preview.TargetType == nil || preview.TargetType.ID != "dst_story" {
		t.Fatalf("unexpected complete move preview: %+v", preview)
	}
	if !slices.Contains(preview.DroppedFieldIDs, "src_only") || !slices.Contains(preview.DroppedFieldIDs, "src_files") ||
		!slices.Contains(preview.DroppedFieldIDs, "src_owner") {
		t.Fatalf("expected src_only, src_files, src_owner in droppedFieldIds, got %v", preview.DroppedFieldIDs)
	}
	if !slices.ContainsFunc(preview.DroppedOptions, func(o workitemmodel.RecordMoveDroppedOption) bool {
		return o.SourceFieldID == "src_tags" && o.SourceOptionID == "tag_c"
	}) {
		t.Fatalf("expected tag_c in droppedOptions, got %+v", preview.DroppedOptions)
	}
	if !slices.Equal(preview.DroppedMemberIDs, []string{chen.MemberID()}) {
		t.Fatalf("expected droppedMemberIds=[chen], got %v", preview.DroppedMemberIDs)
	}
	if preview.StaysBehind.RelationCount != 1 || preview.StaysBehind.WorkTimeEntryCount != 1 ||
		!preview.StaysBehind.HasPlan || preview.StaysBehind.FileCount != 2 || preview.StaysBehind.OmittedCommentCount != 0 {
		t.Fatalf("unexpected staysBehind: %+v", preview.StaysBehind)
	}
	_, err = world.WorkItems.SetRecordCommentReaction(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, c2.ID, "rocket", true)
	personalMust(t, err)
	reactedPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, moveInput)
	personalMust(t, err)
	if reactedPreview.PreviewHash != preview.PreviewHash {
		t.Fatal("a source-only reaction invalidated the move proof")
	}
	noComments := false
	withoutComments, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, workitembiz.RecordMoveInput{
		TargetProjectID: targetProject.ID, IncludeComments: &noComments,
	})
	personalMust(t, err)
	if withoutComments.StaysBehind.FileCount != 2 || withoutComments.StaysBehind.OmittedCommentCount != 0 {
		t.Fatalf("excluding comments changed the source file count: %+v", withoutComments.StaysBehind)
	}
	editorPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(zhou), sourceProject.ID, orig.ID, moveInput)
	personalMust(t, err)
	if editorPreview.StaysBehind.HasPlan {
		t.Fatal("draft without visible edits leaked to an assigned editor")
	}

	origLoaded, err := world.WorkItems.Record(ctx, moveWIActor(owner), sourceProject.ID, orig.ID)
	personalMust(t, err)
	// Fail after the target, its copied data and the source termination have been written.
	eventFailure := errors.New("termination event rejected")
	failing := projectfixture.New(db, workitemdata.WithFileStore(store), workitemdata.WithProjectEvents(
		func(_ context.Context, _ *sql.Tx, _ workitemmodel.Actor, projectID, eventType string, _ workitemmodel.ProjectEventResource, _ any, _ workitemtx.EventDetails) error {
			if projectID == sourceProject.ID && eventType == "work_item.terminated" {
				return eventFailure
			}
			return nil
		}))
	_, err = failing.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, moveInput, origLoaded.WorkItemRevision, preview.PreviewHash, "move-idem-1")
	if !errors.Is(err, eventFailure) {
		t.Fatalf("move did not reach the failing termination event: %v", err)
	}
	var residue bool
	personalMust(t, db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM records WHERE tenant_id=$1 AND project_id=$2)
		OR EXISTS (SELECT 1 FROM record_moves WHERE tenant_id=$1 AND source_project_id=$3 AND source_record_id=$4::uuid)`,
		owner.TenantID(), targetProject.ID, sourceProject.ID, orig.ID).Scan(&residue))
	afterRollback, err := world.WorkItems.Record(ctx, moveWIActor(owner), sourceProject.ID, orig.ID)
	personalMust(t, err)
	if residue || afterRollback.Termination != nil || afterRollback.WorkItemRevision != origLoaded.WorkItemRevision {
		t.Fatalf("failed move left a target, attribution or changed source: %+v", afterRollback)
	}

	// The same proof and key must still allocate the first target number.
	moved, err := world.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, moveInput, origLoaded.WorkItemRevision, preview.PreviewHash, "move-idem-1")
	personalMust(t, err)
	if moved.TypeID != "dst_story" || moved.Status != "triage" || moved.Title != orig.Title || moved.DisplayCode != "DST-1" || orig.DisplayCode != "SRC-2" {
		t.Fatalf("unexpected moved header: moved=%+v origCode=%q", moved, orig.DisplayCode)
	}
	if moved.Schedule == nil || moved.Schedule.StartDate != "2026-04-01" || moved.Schedule.DueDate != "2026-04-10" ||
		moved.Schedule.EstimateMinutes == nil || *moved.Schedule.EstimateMinutes != 180 {
		t.Fatalf("unexpected moved schedule: %+v", moved.Schedule)
	}
	if !slices.Equal(moved.AssigneeIDs, []string{owner.MemberID(), zhou.MemberID()}) {
		t.Fatalf("unexpected moved assignees: %v", moved.AssigneeIDs)
	}
	if !slices.Equal(moved.RoleAssignments["dst_dev"], []string{owner.MemberID(), zhou.MemberID()}) ||
		!slices.Equal(moved.RoleAssignments["dst_qa"], []string{zhou.MemberID()}) {
		t.Fatalf("unexpected moved roles: %+v", moved.RoleAssignments)
	}
	var movedTags, movedWatchers []string
	personalMust(t, json.Unmarshal(moved.Values["dst_tags"], &movedTags))
	personalMust(t, json.Unmarshal(moved.Values["dst_watchers"], &movedWatchers))
	if string(moved.Values["dst_summary"]) != `"保留摘要"` ||
		string(moved.Values["dst_priority"]) != `"dst_high"` ||
		!slices.Equal(movedTags, []string{"tag_a", "dst_fe"}) ||
		!slices.Equal(movedWatchers, []string{zhou.MemberID()}) ||
		string(moved.Values["dst_secret"]) != `"机密内容"` ||
		moved.Values["dst_files"] != nil || moved.Values["dst_owner"] != nil {
		t.Fatalf("unexpected moved values: %+v", moved.Values)
	}

	// Comments copied in order with original authors and filtered mentions; no comment_created events on target.
	movedComments, err := world.WorkItems.RecordComments(ctx, moveWIActor(owner), targetProject.ID, moved.ID, workitembiz.RecordPageQuery{Limit: 10})
	personalMust(t, err)
	if len(movedComments.Items) != 2 {
		t.Fatalf("expected 2 copied comments, got %+v", movedComments.Items)
	}
	// RecordComments returns reverse chronological order: c2 then c1.
	if movedComments.Items[0].Body != c2.Body || movedComments.Items[0].AuthorMemberID != zhou.MemberID() ||
		movedComments.Items[1].Body != c1.Body || movedComments.Items[1].AuthorMemberID != owner.MemberID() ||
		movedComments.Items[1].ID == c1.ID || movedComments.Items[0].ParentCommentID != movedComments.Items[1].ID ||
		movedComments.Items[1].ReplyCount == nil || *movedComments.Items[1].ReplyCount != 1 ||
		len(movedComments.Items[0].Reactions) != 0 || len(movedComments.Items[1].Files) != 0 ||
		!movedComments.Items[0].CreatedAt.Equal(c2.CreatedAt) || !movedComments.Items[1].UpdatedAt.Equal(c1.UpdatedAt) ||
		!slices.Equal(movedComments.Items[1].MentionMemberIDs, []string{zhou.MemberID()}) {
		t.Fatalf("unexpected copied comments: %+v", movedComments.Items)
	}
	originalComments, err := world.WorkItems.RecordComments(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, workitembiz.RecordPageQuery{Limit: 10})
	personalMust(t, err)
	if len(originalComments.Items) != 2 || len(originalComments.Items[0].Reactions) != 1 ||
		len(originalComments.Items[1].Files) != 1 || originalComments.Items[1].Files[0].ID != commentUpload.ID {
		t.Fatalf("lost source comment data: %+v", originalComments.Items)
	}
	var targetCommentEvents int
	personalMust(t, db.QueryRowContext(ctx, `SELECT count(*) FROM event_outbox
		WHERE tenant_id = $1 AND project_id = $2 AND event_type IN ('work_item.comment_created','work_item.comment_mentioned','work_item.followed')`,
		owner.TenantID(), targetProject.ID).Scan(&targetCommentEvents))
	if targetCommentEvents != 0 {
		t.Fatalf("expected 0 comment or follower events on target, got %d", targetCommentEvents)
	}

	// Follower copied silently for zhou (member of target), omitted for chen.
	movedFollowers, err := world.WorkItems.RecordFollowers(ctx, moveWIActor(owner), targetProject.ID, moved.ID, workitembiz.RecordPageQuery{Limit: 10})
	personalMust(t, err)
	if len(movedFollowers.Items) != 1 || movedFollowers.Items[0].MemberID != zhou.MemberID() {
		t.Fatalf("unexpected moved followers: %+v", movedFollowers.Items)
	}

	// History & events: work_item.created with origin="move" on target; work_item.terminated with reasonId="moved" on source.
	targetHist, err := world.WorkItems.RecordHistory(ctx, moveWIActor(owner), targetProject.ID, moved.ID, workitembiz.RecordPageQuery{Limit: 10})
	personalMust(t, err)
	if !slices.ContainsFunc(targetHist.Items, func(e workitembiz.RecordHistoryEntry) bool {
		if e.Type != "work_item.created" {
			return false
		}
		var data map[string]any
		return json.Unmarshal(e.Data, &data) == nil && data["origin"] == "move"
	}) {
		t.Fatalf("missing work_item.created with origin=move in target history: %+v", targetHist.Items)
	}

	// 2. Repeated request with same Idempotency-Key replays the created item; different payload conflicts.
	replayed, err := world.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, moveInput, origLoaded.WorkItemRevision, preview.PreviewHash, "move-idem-1")
	personalMust(t, err)
	if replayed.ID != moved.ID || replayed.WorkItemRevision != moved.WorkItemRevision {
		t.Fatalf("idempotency replay mismatch: got %+v want id=%s rev=%s", replayed, moved.ID, moved.WorkItemRevision)
	}
	var creations, terminations int
	personalMust(t, db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE project_id=$2 AND resource_id=$3 AND event_type='work_item.created' AND details->>'origin'='move'),
		count(*) FILTER (WHERE project_id=$4 AND resource_id=$5 AND event_type='work_item.terminated' AND details->>'reasonId'='moved')
		FROM audit_events WHERE tenant_id=$1`, owner.TenantID(), targetProject.ID, moved.ID, sourceProject.ID, orig.ID).Scan(&creations, &terminations))
	if creations != 1 || terminations != 1 {
		t.Fatalf("move and replay produced %d creations and %d terminations", creations, terminations)
	}
	_, err = world.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, workitembiz.RecordMoveInput{
		TargetProjectID: targetProject.ID, IncludeComments: &noComments,
	}, origLoaded.WorkItemRevision, preview.PreviewHash, "move-idem-1")
	requireMoveDomainErr(t, err, http.StatusConflict, "idempotency_conflict")

	// 3. movedTo and movedFrom for readers with and without access to the counterpart project.
	origAfterOwner, err := world.WorkItems.Record(ctx, moveWIActor(owner), sourceProject.ID, orig.ID)
	personalMust(t, err)
	if origAfterOwner.Termination == nil || origAfterOwner.Termination.ReasonID != "moved" {
		t.Fatalf("expected original terminated with reason moved, got %+v", origAfterOwner.Termination)
	}
	if origAfterOwner.MovedTo == nil || origAfterOwner.MovedTo.ProjectID != targetProject.ID ||
		origAfterOwner.MovedTo.RecordID != moved.ID || origAfterOwner.MovedTo.DisplayCode != moved.DisplayCode ||
		origAfterOwner.MovedTo.Title != moved.Title {
		t.Fatalf("unexpected movedTo for owner: %+v", origAfterOwner.MovedTo)
	}
	movedAfterOwner, err := world.WorkItems.Record(ctx, moveWIActor(owner), targetProject.ID, moved.ID)
	personalMust(t, err)
	if movedAfterOwner.MovedFrom == nil || movedAfterOwner.MovedFrom.ProjectID != sourceProject.ID ||
		movedAfterOwner.MovedFrom.RecordID != orig.ID || movedAfterOwner.MovedFrom.DisplayCode != orig.DisplayCode ||
		movedAfterOwner.MovedFrom.Title != orig.Title {
		t.Fatalf("unexpected movedFrom for owner: %+v", movedAfterOwner.MovedFrom)
	}
	// chen can read source but NOT target -> movedTo must be absent.
	origAfterChen, err := world.WorkItems.Record(ctx, moveWIActor(chen), sourceProject.ID, orig.ID)
	personalMust(t, err)
	if origAfterChen.MovedTo != nil {
		t.Fatalf("expected movedTo absent for reader without target access, got %+v", origAfterChen.MovedTo)
	}
	// lin can read target but NOT source -> movedFrom must be absent.
	movedAfterLin, err := world.WorkItems.Record(ctx, moveWIActor(lin), targetProject.ID, moved.ID)
	personalMust(t, err)
	if movedAfterLin.MovedFrom != nil {
		t.Fatalf("expected movedFrom absent for reader without source access, got %+v", movedAfterLin.MovedFrom)
	}

	// 4. resumeRecord on the moved original is refused with 409 record_was_moved.
	_, err = world.WorkItems.ResumeRecord(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, workitembiz.ResumeRecordInput{
		Revision: origAfterOwner.WorkItemRevision,
	})
	requireMoveDomainErr(t, err, http.StatusConflict, "record_was_moved")
	caps, err := world.WorkItems.RecordCapabilities(ctx, moveWIActor(owner), sourceProject.ID, []string{orig.ID})
	personalMust(t, err)
	if slices.Contains(caps.Items[0].Actions, workitembiz.RecordCapabilityResume) {
		t.Fatalf("moved record capabilities unexpectedly include resume: %v", caps.Items[0].Actions)
	}

	// 5. Explicit fieldMapping and optionMapping win over automatic mapping.
	explicitItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "显式映射测试",
		Values: map[string]json.RawMessage{
			"src_custom":   json.RawMessage(`"显式自定义值"`),
			"src_priority": json.RawMessage(`"p2"`),
		},
	}, "")
	personalMust(t, err)
	_, err = world.WorkItems.CreateRecordComment(ctx, moveWIActor(owner), sourceProject.ID, explicitItem.ID, workitembiz.CreateRecordCommentInput{Body: "仅留在原项目"}, "")
	personalMust(t, err)
	explicitInput := workitembiz.RecordMoveInput{
		TargetProjectID: targetProject.ID,
		IncludeComments: &noComments,
		FieldMapping: []workitemmodel.RecordTypeChangeFieldMapping{
			{SourceFieldID: "src_custom", TargetFieldID: "dst_custom"},
		},
		OptionMapping: []workitemmodel.RecordMoveOptionMapping{
			{SourceFieldID: "src_priority", SourceOptionID: "p2", TargetOptionID: "dst_med"},
		},
	}
	explicitPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, explicitItem.ID, explicitInput)
	personalMust(t, err)
	if !explicitPreview.CanMove || len(explicitPreview.DroppedOptions) != 0 {
		t.Fatalf("expected explicit mapping preview viable, got %+v", explicitPreview)
	}
	explicitMoved, err := world.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, explicitItem.ID, explicitInput, explicitItem.WorkItemRevision, explicitPreview.PreviewHash, "")
	personalMust(t, err)
	if string(explicitMoved.Values["dst_custom"]) != `"显式自定义值"` || string(explicitMoved.Values["dst_priority"]) != `"dst_med"` {
		t.Fatalf("explicit mapping values mismatch: %+v", explicitMoved.Values)
	}
	omitted, err := world.WorkItems.RecordComments(ctx, moveWIActor(owner), targetProject.ID, explicitMoved.ID, workitembiz.RecordPageQuery{Limit: 10})
	personalMust(t, err)
	if len(omitted.Items) != 0 {
		t.Fatalf("comments copied despite opt-out: %+v", omitted.Items)
	}

	// 6. Missing required target field blocks preview and move.
	reqItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "缺少必填字段",
	}, "")
	personalMust(t, err)
	missingInput := workitembiz.RecordMoveInput{TargetProjectID: targetProject.ID, TypeID: "dst_strict"}
	missingPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, reqItem.ID, missingInput)
	personalMust(t, err)
	if missingPreview.CanMove || missingPreview.PreviewHash != "" || !slices.Equal(missingPreview.MissingFieldIDs, []string{"dst_required"}) ||
		!slices.Contains(moveBlockerCodes(missingPreview.Blockers), "record_move_missing_required_fields") {
		t.Fatalf("expected missing required field blocker, got %+v", missingPreview)
	}
	_, err = world.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, reqItem.ID, missingInput, reqItem.WorkItemRevision, missingPreview.PreviewHash, "")
	requireMoveDomainErr(t, err, http.StatusBadRequest, "invalid_record_move_preview")

	// Archive authority alone does not expose a private draft or another member's time.
	_, err = db.ExecContext(ctx, `INSERT INTO record_plan_drafts (tenant_id, project_id, record_id, revision)
		VALUES ($1, $2, $3::uuid, 1)`, owner.TenantID(), sourceProject.ID, reqItem.ID)
	personalMust(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO work_time_entries (tenant_id, project_id, record_id, id, member_id, work_date, minutes)
		VALUES ($1, $2, $3::uuid, $4::uuid, $5, '2026-04-04', 30)`,
		owner.TenantID(), sourceProject.ID, reqItem.ID, uuid.Must(uuid.NewV7()).String(), owner.MemberID())
	personalMust(t, err)
	restricted, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(zhou), sourceProject.ID, reqItem.ID, moveInput)
	personalMust(t, err)
	if !restricted.CanMove || restricted.StaysBehind.HasPlan || restricted.StaysBehind.WorkTimeEntryCount != 0 {
		t.Fatalf("private draft or time exposed: %+v", restricted)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO record_plan_revisions
		(tenant_id, project_id, record_id, revision, record_revision, node_schedules, milestones)
		VALUES ($1, $2, $3::uuid, 1, 1, '[]', '[{"id":"release","title":"发布","date":"2026-04-10"}]')`,
		owner.TenantID(), sourceProject.ID, reqItem.ID)
	personalMust(t, err)
	published, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(zhou), sourceProject.ID, reqItem.ID, moveInput)
	personalMust(t, err)
	if !published.StaysBehind.HasPlan || published.PreviewHash == restricted.PreviewHash {
		t.Fatalf("visible milestone missing from preview: %+v", published)
	}

	// 7. Restricted member with a hidden source field: hidden field leaves no hint and is not copied.
	secretItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "隐藏字段测试",
		Values: map[string]json.RawMessage{
			"src_summary": json.RawMessage(`"公开摘要"`),
			"src_secret":  json.RawMessage(`"不应对普通成员泄露"`),
		},
	}, "")
	personalMust(t, err)
	_, err = world.WorkItems.PreviewRecordMove(ctx, moveWIActor(zhou), sourceProject.ID, secretItem.ID, workitembiz.RecordMoveInput{
		TargetProjectID: targetProject.ID,
		FieldMapping:    []workitemmodel.RecordTypeChangeFieldMapping{{SourceFieldID: "src_secret", TargetFieldID: "dst_secret"}},
	})
	requireMoveDomainErr(t, err, http.StatusBadRequest, "invalid_move_field_mapping")
	personalMust(t, world.WorkItems.SetRecordFollower(ctx, moveWIActor(owner), sourceProject.ID, secretItem.ID, owner.MemberID(), true))
	zhouPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(zhou), sourceProject.ID, secretItem.ID, moveInput)
	personalMust(t, err)
	if !zhouPreview.CanMove || slices.Contains(zhouPreview.DroppedFieldIDs, "src_secret") ||
		slices.ContainsFunc(zhouPreview.MappedFields, func(m workitemmodel.RecordTypeChangeFieldMappingPreview) bool { return m.SourceFieldID == "src_secret" }) {
		t.Fatalf("hidden field leaked in preview for restricted member: %+v", zhouPreview)
	}
	// Editing a hidden field must not alter a restricted member's preview proof.
	_, err = world.WorkItems.UpdateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, secretItem.ID, workitembiz.UpdateWorkItemInput{
		Revision: secretItem.WorkItemRevision,
		Values:   map[string]json.RawMessage{"src_secret": json.RawMessage(`"更新后的机密"`)},
	})
	personalMust(t, err)
	zhouPreviewAfterHiddenEdit, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(zhou), sourceProject.ID, secretItem.ID, moveInput)
	personalMust(t, err)
	if zhouPreviewAfterHiddenEdit.PreviewHash != zhouPreview.PreviewHash {
		t.Fatalf("hidden field edit altered restricted previewHash: %q vs %q", zhouPreviewAfterHiddenEdit.PreviewHash, zhouPreview.PreviewHash)
	}
	// Target hidden required field must not disclose its ID to a non-admin caller.
	hiddenReqPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(zhou), sourceProject.ID, secretItem.ID, workitembiz.RecordMoveInput{
		TargetProjectID: targetProject.ID, TypeID: "dst_hidden_req",
	})
	personalMust(t, err)
	if hiddenReqPreview.CanMove || hiddenReqPreview.PreviewHash != "" || len(hiddenReqPreview.MissingFieldIDs) != 0 ||
		!slices.Contains(moveBlockerCodes(hiddenReqPreview.Blockers), "record_move_blocked") {
		t.Fatalf("hidden required target field leaked to non-admin: %+v", hiddenReqPreview)
	}
	zhouLoaded, err := world.WorkItems.Record(ctx, moveWIActor(zhou), sourceProject.ID, secretItem.ID)
	personalMust(t, err)
	zhouMoved, err := world.WorkItems.MoveRecord(ctx, moveWIActor(zhou), sourceProject.ID, secretItem.ID, moveInput, zhouLoaded.WorkItemRevision, zhouPreview.PreviewHash, "zhou-move")
	personalMust(t, err)
	zhouMovedAdmin, err := world.WorkItems.Record(ctx, moveWIActor(owner), targetProject.ID, zhouMoved.ID)
	personalMust(t, err)
	if zhouMovedAdmin.Values["dst_secret"] != nil || string(zhouMovedAdmin.Values["dst_summary"]) != `"公开摘要"` {
		t.Fatalf("hidden field should not be copied by restricted member, got %+v", zhouMovedAdmin.Values)
	}
	var mover string
	personalMust(t, db.QueryRowContext(ctx, `SELECT moved_by_member_id FROM record_moves
		WHERE (tenant_id, source_project_id, source_record_id) = ($1, $2, $3::uuid)`,
		owner.TenantID(), sourceProject.ID, secretItem.ID).Scan(&mover))
	if mover != zhou.MemberID() {
		t.Fatalf("attributed the move to %q", mover)
	}

	followers, err := world.WorkItems.RecordFollowers(ctx, moveWIActor(owner), targetProject.ID, zhouMoved.ID, workitembiz.RecordPageQuery{Limit: 10})
	personalMust(t, err)
	if len(followers.Items) != 0 {
		t.Fatalf("editor subscribed another member: %+v", followers.Items)
	}

	// A receipt must never bypass a later loss of write access.
	for _, projectID := range []string{sourceProject.ID, targetProject.ID} {
		_, err = world.Definition.SetProjectMember(ctx, moveDefActor(owner), projectID, zhou.MemberID(), "viewer")
		personalMust(t, err)
		_, err = world.WorkItems.MoveRecord(ctx, moveWIActor(zhou), sourceProject.ID, secretItem.ID, moveInput, zhouLoaded.WorkItemRevision, zhouPreview.PreviewHash, "zhou-move")
		requireMoveDomainErr(t, err, http.StatusForbidden, "project_read_only")
		_, err = world.Definition.SetProjectMember(ctx, moveDefActor(owner), projectID, zhou.MemberID(), "editor")
		personalMust(t, err)
	}

	// Both projects and the target type require separate checks.
	_, err = world.WorkItems.PreviewRecordMove(ctx, moveWIActor(lin), sourceProject.ID, reqItem.ID, moveInput)
	requireMoveDomainErr(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.WorkItems.PreviewRecordMove(ctx, moveWIActor(fang), targetProject.ID, moved.ID, workitembiz.RecordMoveInput{TargetProjectID: sourceProject.ID})
	requireMoveDomainErr(t, err, http.StatusForbidden, "project_read_only")
	_, err = world.WorkItems.PreviewRecordMove(ctx, moveWIActor(chen), sourceProject.ID, reqItem.ID, moveInput)
	requireMoveDomainErr(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.WorkItems.PreviewRecordMove(ctx, moveWIActor(chen), sourceProject.ID, reqItem.ID, workitembiz.RecordMoveInput{TargetProjectID: "unknown-project"})
	requireMoveDomainErr(t, err, http.StatusNotFound, "project_not_found")
	_, err = world.WorkItems.PreviewRecordMove(ctx, moveWIActor(fang), sourceProject.ID, reqItem.ID, moveInput)
	requireMoveDomainErr(t, err, http.StatusForbidden, "project_read_only")
	_, err = world.WorkItems.PreviewRecordMove(ctx, moveWIActor(zhou), sourceProject.ID, reqItem.ID, workitembiz.RecordMoveInput{
		TargetProjectID: targetProject.ID, TypeID: "dst_admin_only",
	})
	requireMoveDomainErr(t, err, http.StatusForbidden, "record_action_forbidden")

	_, err = world.WorkItems.MoveRecord(ctx, moveWIActor(zhou), sourceProject.ID, reqItem.ID, workitembiz.RecordMoveInput{
		TargetProjectID: targetProject.ID, TypeID: "dst_admin_only",
	}, reqItem.WorkItemRevision, preview.PreviewHash, "")
	requireMoveDomainErr(t, err, http.StatusForbidden, "record_action_forbidden")

	// 9. Stale preview proof returns 409 stale_record_move_preview.
	staleItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "过期预览测试",
	}, "")
	personalMust(t, err)
	stalePreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, staleItem.ID, moveInput)
	personalMust(t, err)
	updatedTitle := "标题已变更"
	staleItemAfter, err := world.WorkItems.UpdateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, staleItem.ID, workitembiz.UpdateWorkItemInput{
		Revision: staleItem.WorkItemRevision,
		Title:    &updatedTitle,
	})
	personalMust(t, err)
	_, err = world.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, staleItem.ID, moveInput, staleItemAfter.WorkItemRevision, stalePreview.PreviewHash, "")
	requireMoveDomainErr(t, err, http.StatusConflict, "stale_record_move_preview")

	// Membership in both projects does not make a restricted target readable.
	privateInput := workitembiz.RecordMoveInput{TargetProjectID: targetProject.ID, TypeID: "dst_private"}
	concealed, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(zhou), sourceProject.ID, staleItem.ID, privateInput)
	personalMust(t, err)
	if concealed.TargetType != nil || concealed.PreviewHash != "" || !slices.Contains(moveBlockerCodes(concealed.Blockers), "record_move_target_type_missing") {
		t.Fatalf("restricted target disclosed: %+v", concealed)
	}
	privatePreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, staleItem.ID, privateInput)
	personalMust(t, err)
	_, err = world.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, staleItem.ID, privateInput, staleItemAfter.WorkItemRevision, privatePreview.PreviewHash, "")
	personalMust(t, err)
	restrictedSource, err := world.WorkItems.Record(ctx, moveWIActor(zhou), sourceProject.ID, staleItem.ID)
	personalMust(t, err)
	if restrictedSource.MovedTo != nil {
		t.Fatalf("restricted target reference disclosed: %+v", restrictedSource.MovedTo)
	}

	// 10. Each blocker: subtask, active subtasks (admin vs non-admin collapse),
	// terminated, frozen, archived, deleted, active sprint, already completed.
	parentItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "含活跃子任务的父事项",
	}, "")
	personalMust(t, err)
	subtaskItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_task", Title: "活跃子任务", OwnerID: parentItem.ID,
	}, "")
	personalMust(t, err)

	_, err = world.WorkItems.PreviewRecordMove(ctx, moveWIActor(zhou), sourceProject.ID, subtaskItem.ID, moveInput)
	requireMoveDomainErr(t, err, http.StatusForbidden, "record_action_forbidden")
	subtaskPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, subtaskItem.ID, workitembiz.RecordMoveInput{
		TargetProjectID: targetProject.ID, TypeID: "dst_story",
	})
	personalMust(t, err)
	if !slices.Contains(moveBlockerCodes(subtaskPreview.Blockers), "record_move_subtask") {
		t.Fatalf("expected record_move_subtask, got %+v", subtaskPreview.Blockers)
	}
	parentAdminPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, parentItem.ID, moveInput)
	personalMust(t, err)
	if !slices.Contains(moveBlockerCodes(parentAdminPreview.Blockers), "record_move_has_active_subtasks") {
		t.Fatalf("expected record_move_has_active_subtasks for admin, got %+v", parentAdminPreview.Blockers)
	}
	parentEditorPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(zhou), sourceProject.ID, parentItem.ID, moveInput)
	personalMust(t, err)
	if !slices.Contains(moveBlockerCodes(parentEditorPreview.Blockers), "record_move_blocked") ||
		slices.Contains(moveBlockerCodes(parentEditorPreview.Blockers), "record_move_has_active_subtasks") {
		t.Fatalf("expected collapsed record_move_blocked for non-admin, got %+v", parentEditorPreview.Blockers)
	}

	// Terminated (orig is already terminated).
	termPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, orig.ID, moveInput)
	personalMust(t, err)
	if termPreview.PreviewHash != "" || !slices.Contains(moveBlockerCodes(termPreview.Blockers), "record_move_terminated") {
		t.Fatalf("expected record_move_terminated, got %+v", termPreview.Blockers)
	}

	// Frozen.
	frozenItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "冻结事项",
	}, "")
	personalMust(t, err)
	beforeFreeze, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, frozenItem.ID, moveInput)
	personalMust(t, err)
	_, err = world.WorkItems.FreezeRecord(ctx, moveWIActor(owner), sourceProject.ID, frozenItem.ID, workitembiz.FreezeRecordInput{
		Revision: frozenItem.WorkItemRevision,
	})
	personalMust(t, err)
	frozenPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, frozenItem.ID, moveInput)
	personalMust(t, err)
	if frozenPreview.PreviewHash != "" || !slices.Contains(moveBlockerCodes(frozenPreview.Blockers), "record_move_frozen") {
		t.Fatalf("expected record_move_frozen, got %+v", frozenPreview.Blockers)
	}

	_, err = world.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, frozenItem.ID, moveInput, frozenItem.WorkItemRevision, beforeFreeze.PreviewHash, "")
	requireMoveDomainErr(t, err, http.StatusConflict, "stale_record_move_preview")

	// Archived.
	archivedItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "归档事项",
	}, "")
	personalMust(t, err)
	_, err = world.WorkItems.SetRecordArchived(ctx, moveWIActor(owner), sourceProject.ID, archivedItem.ID, archivedItem.WorkItemRevision, true)
	personalMust(t, err)
	archivedPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, archivedItem.ID, moveInput)
	personalMust(t, err)
	if !slices.Contains(moveBlockerCodes(archivedPreview.Blockers), "record_move_archived") {
		t.Fatalf("expected record_move_archived, got %+v", archivedPreview.Blockers)
	}

	// Deleted.
	deletedItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "已删除事项",
	}, "")
	personalMust(t, err)
	beforeDelete, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, deletedItem.ID, moveInput)
	personalMust(t, err)
	personalMust(t, world.WorkItems.DeleteRecord(ctx, moveWIActor(owner), sourceProject.ID, deletedItem.ID, deletedItem.WorkItemRevision))
	deletedPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, deletedItem.ID, moveInput)
	personalMust(t, err)
	if !slices.Contains(moveBlockerCodes(deletedPreview.Blockers), "record_move_deleted") {
		t.Fatalf("expected record_move_deleted, got %+v", deletedPreview.Blockers)
	}
	_, err = world.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, deletedItem.ID, moveInput, deletedItem.WorkItemRevision, beforeDelete.PreviewHash, "")
	requireMoveDomainErr(t, err, http.StatusConflict, "stale_record_move_preview")

	// Already completed (blocks termination too).
	doneItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "已完成事项",
	}, "")
	personalMust(t, err)
	doneStatus := "done"
	_, err = world.WorkItems.UpdateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, doneItem.ID, workitembiz.UpdateWorkItemInput{
		Revision: doneItem.WorkItemRevision,
		Status:   &doneStatus,
	})
	personalMust(t, err)
	donePreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, doneItem.ID, moveInput)
	personalMust(t, err)
	if !slices.Contains(moveBlockerCodes(donePreview.Blockers), "record_move_already_completed") {
		t.Fatalf("expected record_move_already_completed, got %+v", donePreview.Blockers)
	}

	// Active sprint.
	sprintItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_sprint", Title: "进行中迭代",
	}, "")
	personalMust(t, err)
	_, err = world.WorkItems.UpdateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, sprintItem.ID, workitembiz.UpdateWorkItemInput{
		Revision: sprintItem.WorkItemRevision,
		Status:   &doing,
	})
	personalMust(t, err)
	sprintPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, sprintItem.ID, workitembiz.RecordMoveInput{
		TargetProjectID: targetProject.ID, TypeID: "dst_story",
	})
	personalMust(t, err)
	if !slices.Contains(moveBlockerCodes(sprintPreview.Blockers), "record_move_active_sprint") {
		t.Fatalf("expected record_move_active_sprint, got %+v", sprintPreview.Blockers)
	}

	// 11. Two concurrent moves at the same time: exactly one succeeds, one fails with 409, one row in record_moves.
	raceItem, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "并发移动测试",
	}, "")
	personalMust(t, err)
	racePreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, raceItem.ID, moveInput)
	personalMust(t, err)

	var wg sync.WaitGroup
	errsCh := make(chan error, 2)
	start := make(chan struct{})
	for _, key := range []string{"race-key-a", "race-key-b"} {
		wg.Add(1)
		go func(idemKey string) {
			defer wg.Done()
			<-start
			_, moveErr := world.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, raceItem.ID, moveInput, raceItem.WorkItemRevision, racePreview.PreviewHash, idemKey)
			errsCh <- moveErr
		}(key)
	}
	close(start)
	wg.Wait()
	close(errsCh)

	var okCount, conflictCount int
	for moveErr := range errsCh {
		if moveErr == nil {
			okCount++
			continue
		}
		var domainErr *errs.Error
		if errors.As(moveErr, &domainErr) && domainErr.Status == http.StatusConflict {
			conflictCount++
			continue
		}
		t.Fatalf("unexpected concurrent move error: %v", moveErr)
	}
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("concurrent moves: ok=%d conflict=%d, want 1 and 1", okCount, conflictCount)
	}
	var moveRowCount int
	personalMust(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_moves
		WHERE tenant_id = $1 AND source_project_id = $2 AND source_record_id = $3::uuid`,
		owner.TenantID(), sourceProject.ID, raceItem.ID).Scan(&moveRowCount))
	if moveRowCount != 1 {
		t.Fatalf("expected 1 record_moves row after concurrent moves, got %d", moveRowCount)
	}

	// 12. Chain move (src -> dst -> src), target purge tombstoning, and opposite-direction concurrency.
	root, err := world.WorkItems.CreateRecordComment(ctx, moveWIActor(owner), targetProject.ID, explicitMoved.ID,
		workitembiz.CreateRecordCommentInput{Body: "已删除的原文"}, "")
	personalMust(t, err)
	reply, err := world.WorkItems.CreateRecordComment(ctx, moveWIActor(owner), targetProject.ID, explicitMoved.ID,
		workitembiz.CreateRecordCommentInput{Body: "保留回复", ParentCommentID: root.ID}, "")
	personalMust(t, err)
	personalMust(t, world.WorkItems.DeleteRecordComment(ctx, moveWIActor(owner), targetProject.ID, explicitMoved.ID, root.ID, root.Revision))
	backInput := workitembiz.RecordMoveInput{TargetProjectID: sourceProject.ID}
	chainPreview, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), targetProject.ID, explicitMoved.ID, backInput)
	personalMust(t, err)
	if !chainPreview.CanMove {
		t.Fatalf("expected chain move viable, got %+v", chainPreview)
	}
	movedAgain, err := world.WorkItems.MoveRecord(ctx, moveWIActor(owner), targetProject.ID, explicitMoved.ID, backInput, explicitMoved.WorkItemRevision, chainPreview.PreviewHash, "")
	personalMust(t, err)
	thread, err := world.WorkItems.RecordComments(ctx, moveWIActor(owner), sourceProject.ID, movedAgain.ID, workitembiz.RecordPageQuery{})
	personalMust(t, err)
	if len(thread.Items) != 2 || thread.Items[0].Body != reply.Body || thread.Items[0].ParentCommentID != thread.Items[1].ID ||
		!thread.Items[1].Deleted || thread.Items[1].Body != "" || thread.Items[1].AuthorMemberID != "" || len(thread.Items[1].MentionMemberIDs) != 0 {
		t.Fatalf("move lost the reply or restored a deleted root: %+v", thread.Items)
	}
	midItem, err := world.WorkItems.Record(ctx, moveWIActor(owner), targetProject.ID, explicitMoved.ID)
	personalMust(t, err)
	if midItem.MovedFrom == nil || midItem.MovedFrom.RecordID != explicitItem.ID ||
		midItem.MovedTo == nil || midItem.MovedTo.RecordID != movedAgain.ID {
		t.Fatalf("expected middle item to carry both movedFrom and movedTo, got from=%+v to=%+v", midItem.MovedFrom, midItem.MovedTo)
	}
	// Permanently deleting the target leaves the move tombstone so resume stays refused.
	_, err = db.ExecContext(ctx, `DELETE FROM records WHERE (tenant_id, project_id, id) = ($1, $2, $3::uuid)`,
		owner.TenantID(), sourceProject.ID, movedAgain.ID)
	personalMust(t, err)
	midAfterPurge, err := world.WorkItems.Record(ctx, moveWIActor(owner), targetProject.ID, explicitMoved.ID)
	personalMust(t, err)
	if midAfterPurge.MovedTo != nil {
		t.Fatalf("expected movedTo absent after target purge, got %+v", midAfterPurge.MovedTo)
	}
	_, err = world.WorkItems.ResumeRecord(ctx, moveWIActor(owner), targetProject.ID, explicitMoved.ID, workitembiz.ResumeRecordInput{
		Revision: midAfterPurge.WorkItemRevision,
	})
	requireMoveDomainErr(t, err, http.StatusConflict, "record_was_moved")

	// Opposite-direction concurrent moves (A->B while B->A) must both succeed without deadlock.
	oppA, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), sourceProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "src_story", Title: "双向并发 A",
	}, "")
	personalMust(t, err)
	oppB, err := world.WorkItems.CreateWorkItem(ctx, moveWIActor(owner), targetProject.ID, workitembiz.CreateWorkItemInput{
		TypeID: "dst_story", Title: "双向并发 B",
	}, "")
	personalMust(t, err)
	prevAB, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, oppA.ID, moveInput)
	personalMust(t, err)
	prevBA, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), targetProject.ID, oppB.ID, backInput)
	personalMust(t, err)
	var oppWG sync.WaitGroup
	oppErrs := make(chan error, 2)
	oppStart := make(chan struct{})
	oppWG.Add(2)
	go func() {
		defer oppWG.Done()
		<-oppStart
		_, e := world.WorkItems.MoveRecord(ctx, moveWIActor(owner), sourceProject.ID, oppA.ID, moveInput, oppA.WorkItemRevision, prevAB.PreviewHash, "")
		oppErrs <- e
	}()
	go func() {
		defer oppWG.Done()
		<-oppStart
		_, e := world.WorkItems.MoveRecord(ctx, moveWIActor(owner), targetProject.ID, oppB.ID, backInput, oppB.WorkItemRevision, prevBA.PreviewHash, "")
		oppErrs <- e
	}()
	close(oppStart)
	oppWG.Wait()
	close(oppErrs)
	for e := range oppErrs {
		personalMust(t, e)
	}

	t.Run("a deleted root occupies a slot at the comment cap", func(t *testing.T) {
		root, err := world.WorkItems.CreateRecordComment(ctx, moveWIActor(owner), sourceProject.ID, peer.ID,
			workitembiz.CreateRecordCommentInput{Body: "保留讨论位置"}, "")
		personalMust(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO record_comments
			(id,tenant_id,project_id,record_id,parent_comment_id,author_member_id,body)
			SELECT ('0199f004-0000-7000-8000-' || lpad(to_hex(n),12,'0'))::uuid,$1,$2,$3::uuid,$4::uuid,$5,'回复' FROM generate_series(1,$6::integer) AS fixture(n)`,
			owner.TenantID(), sourceProject.ID, peer.ID, root.ID, owner.MemberID(), workitembiz.MaxMoveComments)
		personalMust(t, err)
		personalMust(t, world.WorkItems.DeleteRecordComment(ctx, moveWIActor(owner), sourceProject.ID, peer.ID, root.ID, root.Revision))
		capped, err := world.WorkItems.PreviewRecordMove(ctx, moveWIActor(owner), sourceProject.ID, peer.ID, moveInput)
		personalMust(t, err)
		if capped.StaysBehind.OmittedCommentCount != 1 {
			t.Fatalf("expected space for the deleted parent and all but one reply, got %+v", capped.StaysBehind)
		}
	})
}
