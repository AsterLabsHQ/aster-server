package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/nodecomplete"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/attachmentfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestRecordRanksOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: "看板手动排序"})
	must(t, err)
	other, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: "另一个项目"})
	must(t, err)
	for member, role := range map[string]string{editor.MemberID: "editor", viewer.MemberID: "viewer"} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member, role)
		must(t, err)
	}
	publish := func(projectID string) configmodel.ProjectConfig {
		t.Helper()
		config, err := editAPITestProjectDefinition(t, world, owner, projectID, func(definition *configmodel.ProjectDefinition) {
			revision := definition.Revision
			*definition = projectfixture.SampleDefinition()
			definition.Revision = revision
			definition.Types[1].Visibility = "participants"
		})
		must(t, err)
		return config
	}
	publish(other.ID)
	config := publish(project.ID)

	items := make(map[string]workitemmodel.Record)
	create := func(projectID, kind, title string) {
		t.Helper()
		items[title], err = createAPITestRecord(t, world.WorkItems, ctx, owner, projectID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}, "")
		must(t, err)
	}
	ids := func(titles string) []string {
		var result []string
		for _, title := range strings.Fields(titles) {
			result = append(result, items[title].ID)
		}
		return result
	}
	// order reads the whole project page by page, so it also covers the cursor.
	order := func(actor testworld.Actor, direction string, statuses ...string) string {
		t.Helper()
		var titles []string
		input := workitemquery.RecordQueryInput{Limit: 2, StatusIDs: statuses,
			FieldSorts: []viewsmodel.RecordFieldSort{{Property: "manual", Direction: direction}}}
		for {
			page, err := world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
			must(t, err)
			for _, item := range page.Items {
				titles = append(titles, item.Title)
			}
			if input.Cursor = page.NextCursor; input.Cursor == "" {
				return strings.Join(titles, " ")
			}
		}
	}
	expect := func(want string) {
		t.Helper()
		if got := order(owner, "asc"); got != want {
			t.Fatalf("order = %s, want %s", got, want)
		}
	}
	rank := func(titles string, placement workitembiz.RecordPlacement) error {
		return world.WorkItems.RankRecords(ctx, workItemActorForAPITest(t, editor), project.ID, workitembiz.RecordRankInput{RecordIDs: ids(titles), Placement: placement})
	}
	before := func(title string) workitembiz.RecordPlacement {
		return workitembiz.RecordPlacement{BeforeID: items[title].ID}
	}
	after := func(title string) workitembiz.RecordPlacement {
		return workitembiz.RecordPlacement{AfterID: items[title].ID}
	}

	for _, title := range []string{"A", "B", "C", "D", "E"} {
		create(project.ID, "bug", title)
	}
	create(other.ID, "bug", "foreign")
	expect("A B C D E")
	revision := currentWorkItemRevision(t, world, editor, project.ID, items["C"].ID)
	must(t, rank("C", before("A")))
	expect("C A B D E")
	must(t, rank("E D", after("C")))
	expect("C E D A B")
	if got := order(editor, "desc"); got != "B A D E C" {
		t.Fatalf("descending order = %s", got)
	}
	if currentWorkItemRevision(t, world, editor, project.ID, items["C"].ID) != revision {
		t.Fatal("moving an item changed its revision")
	}

	// Items created later come after an item that was moved to the end.
	create(project.ID, "bug", "F")
	must(t, rank("A", after("F")))
	create(project.ID, "bug", "G")
	expect("C E D B F A G")

	// The editor cannot see H, but moving next to its neighbor keeps it in place.
	create(project.ID, "requirement", "H")
	create(project.ID, "bug", "I")
	must(t, rank("I", after("G")))
	expect("C E D B F A G I H")
	if got := order(editor, "asc"); got != "C E D B F A G I" {
		t.Fatalf("editor order = %s", got)
	}

	for name, trial := range map[string]struct {
		actor     testworld.Actor
		titles    string
		placement workitembiz.RecordPlacement
		status    int
		code      string
	}{
		"viewer":           {viewer, "A", before("C"), http.StatusForbidden, "project_read_only"},
		"hidden item":      {editor, "H", before("C"), http.StatusNotFound, "record_not_found"},
		"hidden anchor":    {editor, "A", before("H"), http.StatusConflict, "stale_record_placement"},
		"foreign anchor":   {owner, "A", before("foreign"), http.StatusConflict, "stale_record_placement"},
		"foreign item":     {owner, "foreign", before("A"), http.StatusNotFound, "record_not_found"},
		"moved anchor":     {editor, "A B", before("B"), http.StatusBadRequest, "invalid_record_placement"},
		"no anchor":        {editor, "A", workitembiz.RecordPlacement{}, http.StatusBadRequest, "invalid_record_placement"},
		"two anchors":      {editor, "A", workitembiz.RecordPlacement{BeforeID: items["B"].ID, AfterID: items["C"].ID}, http.StatusBadRequest, "invalid_record_placement"},
		"malformed anchor": {editor, "A", workitembiz.RecordPlacement{AfterID: "B"}, http.StatusBadRequest, "invalid_record_placement"},
	} {
		err := world.WorkItems.RankRecords(ctx, workItemActorForAPITest(t, trial.actor), project.ID,
			workitembiz.RecordRankInput{RecordIDs: ids(trial.titles), Placement: trial.placement})
		t.Log(name)
		requireDomainError(t, err, trial.status, trial.code)
	}
	expect("C E D B F A G I H")

	// A transition can place the items in the same command.
	transition := func(title string, placement workitembiz.RecordPlacement) workitembiz.RecordBatchTransitionInput {
		return workitembiz.RecordBatchTransitionInput{ExpectedConfigRevision: config.Revision, Placement: &placement, Items: []workitemmodel.RecordBatchTransitionItem{
			{ID: items[title].ID, Revision: currentWorkItemRevision(t, world, owner, project.ID, items[title].ID), Status: "closed"}}}
	}
	subject := workItemActorForAPITest(t, owner)
	apply := func(input workitembiz.RecordBatchTransitionInput) error {
		t.Helper()
		preview, err := world.WorkItems.PreviewRecordBatchTransition(ctx, subject, project.ID, input)
		must(t, err)
		input.PreviewHash = preview.PreviewHash
		_, err = world.WorkItems.ApplyRecordBatchTransition(ctx, subject, project.ID, input)
		return err
	}
	must(t, apply(transition("G", before("E"))))
	must(t, apply(transition("B", before("G"))))
	expect("C B G E D F A I H")
	if got := order(editor, "asc", "closed"); got != "B G" {
		t.Fatalf("closed column = %s", got)
	}
	placed := transition("D", after("B"))
	preview, err := world.WorkItems.PreviewRecordBatchTransition(ctx, subject, project.ID, placed)
	must(t, err)
	changed := after("G")
	placed.PreviewHash, placed.Placement = preview.PreviewHash, &changed
	_, err = world.WorkItems.ApplyRecordBatchTransition(ctx, subject, project.ID, placed)
	requireDomainError(t, err, http.StatusConflict, "invalid_record_batch_preview")

	// A full gap makes the project spread its ranks again without a new order.
	low, high := strings.Repeat("-", 127)+"1", strings.Repeat("-", 127)+"2"
	_, err = db.ExecContext(ctx, `UPDATE records SET manual_rank = CASE id WHEN $3::uuid THEN $5 ELSE $6 END
		WHERE (tenant_id, project_id) = ($1, $2) AND id IN ($3::uuid, $4::uuid)`,
		owner.TenantID, project.ID, items["F"].ID, items["A"].ID, low, high)
	must(t, err)
	expect("F A C B G E D I H")
	must(t, rank("I", after("F")))
	expect("F I A C B G E D H")
	var longest int
	must(t, db.QueryRowContext(ctx, `SELECT max(length(manual_rank)) FROM records WHERE (tenant_id, project_id) = ($1, $2)`,
		owner.TenantID, project.ID).Scan(&longest))
	if longest > 16 {
		t.Fatalf("ranks were not spread again: the longest has %d characters", longest)
	}
	create(project.ID, "bug", "J")
	expect("F I A C B G E D H J")

	handler := memberTestHandler(t, world, editor, api.Config{})
	request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project.ID+"/records:rank",
		strings.NewReader(`{"recordIds":["`+items["J"].ID+`"],"placement":{"beforeId":"`+items["F"].ID+`"}}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("rank returned HTTP %d %s", response.Code, response.Body)
	}
	expect("J F I A C B G E D H")

	// Two people moving at once both succeed.
	results := make(chan error, 2)
	for _, title := range []string{"D", "E"} {
		go func() { results <- rank(title, before("J")) }()
	}
	must(t, <-results)
	must(t, <-results)
	if got := strings.Fields(order(owner, "asc")); !slices.Contains([]string{"D E J", "E D J"}, strings.Join(got[:3], " ")) || len(got) != 10 {
		t.Fatalf("concurrent moves lost an item: %v", got)
	}
}

func TestRecordWindowsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "窗口与分组")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[1].Visibility = "participants"
	options := []configmodel.Option{{ID: "web", Label: "网页"}, {ID: "api", Label: "接口"}}
	for _, field := range []configmodel.ProjectField{
		{ID: "owner", Key: "owner", Name: "负责人", Kind: "member"},
		{ID: "squad", Key: "squad", Name: "小组", Kind: "multi_member"},
		{ID: "areas", Key: "areas", Name: "模块", Kind: "multi_select", Options: options},
		{ID: "ready", Key: "ready", Name: "就绪", Kind: "boolean"},
		{ID: "score", Key: "score", Name: "估分", Kind: "number"},
		{ID: "labels", Key: "labels", Name: "标签", Kind: "tags"},
		{ID: "level", Key: "level", Name: "受限等级", Kind: "select", Options: options},
		{ID: "doubled", Key: "doubled", Name: "公式估分", Kind: "formula",
			Formula: &configmodel.FormulaDefinition{ResultKind: "number", Expression: configmodel.FormulaExpression{Op: "field", FieldID: "score"}}},
	} {
		draft.Fields = append(draft.Fields, field)
		binding := configmodel.ProjectFieldBinding{FieldID: field.ID}
		if field.ID == "level" {
			binding.ReadRoleIDs = []string{"qa"}
		}
		draft.Types[0].FieldBindings = append(draft.Types[0].FieldBindings, binding)
	}
	audit := draft.Workflows[0]
	audit.ID, audit.Key, audit.Statuses = "audit-flow", "audit-flow", slices.Clone(audit.Statuses)
	audit.Statuses[0].Name = "内部核查"
	draft.Workflows = append(draft.Workflows, audit)
	draft.Types = append(draft.Types, configmodel.ProjectWorkItemType{ID: "audit", Key: "audit", Name: "核查", Visibility: "participants",
		WorkflowIDs: []string{audit.ID}, DefaultWorkflowID: audit.ID})
	release := publishViewFixtureTemplate(t, world, admin, space.ID, draft)
	project, err := createViewFixtureProjectFromTemplate(ctx, world, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "窗口与分组", SpaceID: space.ID}, release)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	names, ids := make(map[string]string), make(map[string]string)
	create := func(kind, name string, values map[string]any) {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: kind, Title: name, Values: make(map[string]json.RawMessage)}
		for id, value := range values {
			raw, err := json.Marshal(value)
			must(t, err)
			input.Values[id] = raw
		}
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, input, "")
		must(t, err)
		names[record.ID], ids[name] = name, record.ID
	}
	create("bug", "a", map[string]any{"priority": "urgent", "owner": editor.MemberID, "squad": []string{editor.MemberID, admin.MemberID},
		"areas": []string{"api", "web"}, "ready": true, "score": 1, "level": "web", "labels": []string{"登录", "API"}})
	create("bug", "b", map[string]any{"priority": "normal", "owner": admin.MemberID, "areas": []string{"api"}, "ready": false, "score": 2, "labels": []string{"API"}})
	create("bug", "c", map[string]any{"priority": "normal", "score": 3, "labels": []string{"api 网关"}})
	create("bug", "d", map[string]any{"priority": "normal", "ready": true, "score": 4})
	create("bug", "e", map[string]any{"priority": "urgent"})
	create("requirement", "f", nil)
	_, err = db.ExecContext(ctx, `UPDATE records SET status='closed' WHERE (tenant_id,project_id)=($1,$2) AND id = ANY($3::uuid[])`,
		admin.TenantID, project.ID, []string{ids["a"], ids["b"]})
	must(t, err)
	_, err = db.ExecContext(ctx, `DELETE FROM record_assignees WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO record_assignees (tenant_id,project_id,record_id,member_id)
		VALUES ($1,$2,$3,$5),($1,$2,$3,$6),($1,$2,$4,$5)`, admin.TenantID, project.ID, ids["a"], ids["b"], admin.MemberID, editor.MemberID)
	must(t, err)

	bugs := []string{"bug"}
	query := func(actor testworld.Actor, input workitemquery.RecordQueryInput) (string, workitemquery.RecordQueryPage) {
		t.Helper()
		page, err := world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
		must(t, err)
		var order strings.Builder
		for _, item := range page.Items {
			order.WriteString(names[item.ID])
		}
		return order.String(), page
	}
	// Rows of one import share their creation time, and titles can be equal or
	// differ only after the characters that a field sort compares.
	long := strings.Repeat("长", 130)
	_, err = db.ExecContext(ctx, `UPDATE records SET title=CASE id WHEN $3 THEN '同名' WHEN $4 THEN '同名' WHEN $5 THEN $6::text||'乙' WHEN $7 THEN $6::text||'甲' ELSE title END,
		created_at='2026-01-01' WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID, ids["a"], ids["b"], ids["c"], long, ids["d"])
	must(t, err)
	positive := &viewsmodel.RecordQueryFilter{FieldID: "doubled", Operator: "gte", Value: json.RawMessage("2")}
	open := viewsmodel.RecordQueryFilter{Property: "status", Operator: "none_of", Value: json.RawMessage(`["closed"]`)}
	shut := viewsmodel.RecordQueryFilter{Property: "status", Operator: "eq", Value: json.RawMessage(`"closed"`)}
	high := viewsmodel.RecordQueryFilter{FieldID: "doubled", Operator: "gte", Value: json.RawMessage("3")}
	for name, test := range map[string]struct {
		actor testworld.Actor
		input workitemquery.RecordQueryInput
		want  string
	}{
		"status":             {editor, workitemquery.RecordQueryInput{Filter: &open}, "edc"},
		"status and formula": {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{open, high}}}, "dc"},
		"status or formula":  {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: &viewsmodel.RecordQueryFilter{Any: []viewsmodel.RecordQueryFilter{shut, high}}}, "dcba"},
		"default":            {admin, workitemquery.RecordQueryInput{}, "fedcba"},
		"hidden items":       {editor, workitemquery.RecordQueryInput{}, "edcba"},
		"oldest first":       {editor, workitemquery.RecordQueryInput{Sort: workitemquery.RecordQueryCreatedAsc}, "abcde"},
		"titles":             {editor, workitemquery.RecordQueryInput{Sort: workitemquery.RecordQueryTitleAsc}, "eabcd"},
		"titles down":        {editor, workitemquery.RecordQueryInput{Sort: workitemquery.RecordQueryTitleDesc}, "dcbae"},
		"title field":        {editor, workitemquery.RecordQueryInput{FieldSorts: []workitemquery.RecordFieldSort{{Property: "title", Direction: "asc"}}}, "ebadc"},
		"few titles":         {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: positive, Sort: workitemquery.RecordQueryTitleAsc}, "bcd"},
		"field sort":         {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, FieldSorts: []workitemquery.RecordFieldSort{{FieldID: "score", Direction: "desc"}}}, "dcbae"},
		"formula filter":     {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: positive}, "dcb"},
		"formula sort":       {editor, workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: positive, FormulaSort: &workitemquery.RecordFormulaSort{FieldID: "doubled", Direction: "asc"}}, "bcd"},
		"unassigned":         {editor, workitemquery.RecordQueryInput{Unassigned: true}, "edc"},
		"no match":           {editor, workitemquery.RecordQueryInput{Search: "zzz"}, ""},
	} {
		got, all := query(test.actor, test.input)
		if got != test.want {
			t.Errorf("%s: the cursor page is %q, want %q", name, got, test.want)
		}
		board, err := world.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, test.actor), project.ID, workitemquery.RecordGroupInput{
			Query: &test.input, GroupBy: workitemquery.RecordGroupBy{Property: "status"},
			Windows: []workitemquery.RecordGroupWindow{{StatusID: "closed", Limit: 10}, {StatusID: "open", Limit: 10}, {StatusID: "unknown", Limit: 1}},
		})
		must(t, err)
		if len(board.Windows) != 3 || board.Total != int64(len(all.Items)) {
			t.Fatalf("%s: group count or window count disagrees with query", name)
		}
		for i, status := range []string{"closed", "open", "unknown"} {
			window := board.Windows[i]
			want := slices.DeleteFunc(slices.Clone(all.Items), func(item workitemquery.RecordQueryItem) bool { return item.Status != status })
			if window.StatusID != status || window.Count != int64(len(want)) || window.Items == nil || len(window.Items) != len(want) {
				t.Fatalf("%s: %s returned %d of %d, want %d", name, status, len(window.Items), window.Count, len(want))
			}
			for j, item := range want {
				if !reflect.DeepEqual(window.Items[j].Record, item) {
					t.Errorf("%s: %s card %d disagrees with query record %s", name, status, j, item.ID)
				}
			}
		}
		for offset := 0; offset <= len(test.want)+1; offset++ {
			input := test.input
			input.Offset, input.Limit, input.IncludeTotal = &offset, 2, true
			want := test.want[min(offset, len(test.want)):min(offset+2, len(test.want))]
			got, page := query(test.actor, input)
			if got != want || page.NextCursor != "" || page.Total == nil || *page.Total != int64(len(test.want)) || page.Position != nil {
				t.Errorf("%s: rows from %d are %q of %+v, want %q", name, offset, got, page, want)
			}
		}
		for title, id := range ids {
			input := test.input
			input.PositionOf, input.Limit = id, 1
			_, page := query(test.actor, input)
			at := strings.Index(test.want, title)
			if (at < 0) != (page.Position == nil) || (at >= 0 && *page.Position != int64(at)) {
				t.Errorf("%s: the position of %s is %v, want %d", name, title, page.Position, at)
			}
		}
	}

	for name, test := range map[string]struct {
		actor testworld.Actor
		input workitemquery.RecordSelectionInput
		want  string
		total int64
	}{
		"everything":     {editor, workitemquery.RecordSelectionInput{}, "edcba", 5},
		"a range":        {editor, workitemquery.RecordSelectionInput{Offset: 1, Limit: 2}, "dc", 5},
		"behind the end": {admin, workitemquery.RecordSelectionInput{Offset: 9}, "", 6},
		"formula":        {editor, workitemquery.RecordSelectionInput{Query: &workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: positive}, Limit: 2}, "dc", 3},
		"nothing":        {editor, workitemquery.RecordSelectionInput{Query: &workitemquery.RecordQueryInput{Search: "zzz"}}, "", 0},
	} {
		selection, err := world.WorkItemQuery.SelectRecords(ctx, viewFixtureWorkItemCaller(t, test.actor), project.ID, test.input)
		must(t, err)
		var order strings.Builder
		for _, item := range selection.Items {
			order.WriteString(names[item.ID])
			if want := currentWorkItemRevision(t, world, test.actor, project.ID, item.ID); string(item.WorkItemRevision) != string(want) {
				t.Errorf("%s: the revision of %s is %s, want %s", name, names[item.ID], item.WorkItemRevision, want)
			}
		}
		if order.String() != test.want || selection.Total != test.total {
			t.Errorf("%s: selected %q of %d, want %q of %d", name, order.String(), selection.Total, test.want, test.total)
		}
	}
	_, err = world.WorkItemQuery.SelectRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, workitemquery.RecordSelectionInput{Limit: 5001})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_query")

	group := func(actor testworld.Actor, input workitemquery.RecordGroupInput) (string, error) {
		result, err := world.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
		if err != nil {
			return "", err
		}
		summary := fmt.Sprintf("%d/%d", result.Total, result.Unreadable)
		for _, group := range result.Groups {
			if (input.GroupBy.Property == "status") != (group.StatusName != "" && group.StatusCategory != "") {
				t.Errorf("the group %+v of %+v has the wrong status", group, input.GroupBy)
			}
			key := "-"
			if group.Key != nil {
				key = *group.Key
			}
			summary += fmt.Sprintf(" %s=%d", key, group.Count)
		}
		if result.HasMore {
			summary += " …"
		}
		return summary, nil
	}
	field := func(id string) workitemquery.RecordGroupInput {
		return workitemquery.RecordGroupInput{Query: &workitemquery.RecordQueryInput{TypeIDs: bugs}, GroupBy: workitemquery.RecordGroupBy{FieldID: id}}
	}
	property := func(name string, query *workitemquery.RecordQueryInput) workitemquery.RecordGroupInput {
		return workitemquery.RecordGroupInput{Query: query, GroupBy: workitemquery.RecordGroupBy{Property: name}}
	}
	tags := func(search string, limit int) workitemquery.RecordGroupInput {
		input := field("labels")
		input.Search, input.Limit = search, limit
		return input
	}
	for name, test := range map[string]struct {
		actor testworld.Actor
		input workitemquery.RecordGroupInput
		want  string
	}{
		"tags":            {editor, field("labels"), "5/0 API=2 api 网关=1 登录=1 -=2"},
		"tags with text":  {editor, tags(" Api ", 0), "5/0 API=2 api 网关=1"},
		"first tags":      {editor, tags("", 2), "5/0 API=2 api 网关=1 …"},
		"all tags":        {editor, tags("api", 2), "5/0 API=2 api 网关=1"},
		"unknown tag":     {editor, tags("zzz", 5), "5/0"},
		"first statuses":  {editor, workitemquery.RecordGroupInput{GroupBy: workitemquery.RecordGroupBy{Property: "status"}, Limit: 1}, "5/0 open=3 …"},
		"first of hidden": {editor, workitemquery.RecordGroupInput{Query: &workitemquery.RecordQueryInput{TypeIDs: bugs}, GroupBy: workitemquery.RecordGroupBy{FieldID: "level"}, Limit: 1}, "5/5"},
		"status":          {editor, property("status", nil), "5/0 open=3 closed=2"},
		"type":            {admin, property("type", nil), "6/0 bug=5 requirement=1"},
		"visible types":   {editor, property("type", nil), "5/0 bug=5"},
		"select":          {editor, field("priority"), "5/0 urgent=2 normal=3"},
		"multi select":    {editor, field("areas"), "5/0 web=1 api=2 -=3"},
		"boolean":         {editor, field("ready"), "5/0 false=1 true=2 -=2"},
		"restricted":      {editor, field("level"), "5/5"},
		"readable":        {admin, field("level"), "5/0 web=1 -=4"},
		"filtered":        {editor, property("status", &workitemquery.RecordQueryInput{StatusIDs: []string{"closed"}}), "2/0 closed=2"},
		"formula filter":  {editor, property("status", &workitemquery.RecordQueryInput{TypeIDs: bugs, Filter: positive}), "3/0 open=2 closed=1"},
		"unusable sort":   {editor, property("status", &workitemquery.RecordQueryInput{FormulaSort: &workitemquery.RecordFormulaSort{FieldID: "doubled", Direction: "asc"}}), "5/0 open=3 closed=2"},
		"nothing matches": {editor, property("status", &workitemquery.RecordQueryInput{Search: "zzz"}), "0/0"},
	} {
		if got, err := group(test.actor, test.input); err != nil || got != test.want {
			t.Errorf("%s: groups are %q (%v), want %q", name, got, err, test.want)
		}
	}
	// Members are ordered by name, and the group without a member comes last.
	var adminFirst bool
	must(t, db.QueryRowContext(ctx, `SELECT lower(COALESCE(a.name,ua.nickname,ua.name)) COLLATE "C" < lower(COALESCE(e.name,ue.nickname,ue.name)) COLLATE "C"
		FROM tenant_members a LEFT JOIN users ua ON ua.id=a.user_id CROSS JOIN tenant_members e LEFT JOIN users ue ON ue.id=e.user_id
		WHERE (a.tenant_id,a.id)=($1,$2) AND (e.tenant_id,e.id)=($1,$3)`, admin.TenantID, admin.MemberID, editor.MemberID).Scan(&adminFirst))
	for name, test := range map[string]struct {
		input         workitemquery.RecordGroupInput
		admin, editor int
		empty         int
	}{
		"assignee": {property("assignee", &workitemquery.RecordQueryInput{TypeIDs: bugs}), 2, 1, 3},
		"owner":    {field("owner"), 1, 1, 3},
		"squad":    {field("squad"), 1, 1, 4},
	} {
		members := []string{fmt.Sprintf("%s=%d", admin.MemberID, test.admin), fmt.Sprintf("%s=%d", editor.MemberID, test.editor)}
		if !adminFirst {
			members[0], members[1] = members[1], members[0]
		}
		want := fmt.Sprintf("5/0 %s %s -=%d", members[0], members[1], test.empty)
		if got, err := group(editor, test.input); err != nil || got != want {
			t.Errorf("%s: member groups are %q (%v), want %q", name, got, err, want)
		}
	}
	for name, test := range map[string]struct {
		input workitemquery.RecordGroupInput
		code  string
	}{
		"no type":    {workitemquery.RecordGroupInput{GroupBy: workitemquery.RecordGroupBy{FieldID: "priority"}}, "record_group_requires_type"},
		"text":       {field("evidence"), "invalid_record_group"},
		"formula":    {field("doubled"), "invalid_record_group"},
		"unknown":    {field("missing"), "invalid_record_group"},
		"property":   {property("title", nil), "invalid_record_group"},
		"paged":      {property("status", &workitemquery.RecordQueryInput{PositionOf: ids["a"]}), "invalid_record_query"},
		"search":     {workitemquery.RecordGroupInput{GroupBy: workitemquery.RecordGroupBy{Property: "status"}, Search: "open"}, "invalid_record_group"},
		"limit":      {tags("", 1001), "invalid_record_group"},
		"two groups": {workitemquery.RecordGroupInput{GroupBy: workitemquery.RecordGroupBy{FieldID: "priority", Property: "status"}}, "invalid_record_group"},
	} {
		t.Log(name)
		_, err := group(editor, test.input)
		requireDomainError(t, err, http.StatusBadRequest, test.code)
	}
	stranger := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	_, err = group(stranger, property("status", nil))
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")

	// A status of a hidden type has the same identifier. Its name stays hidden,
	// and a query of other types does not use it.
	create("audit", "z", nil)
	for name, test := range map[string]struct {
		actor testworld.Actor
		query *workitemquery.RecordQueryInput
		want  string
	}{
		"hidden type": {editor, nil, "待处理"}, "all types": {admin, nil, "内部核查"}, "other type": {admin, &workitemquery.RecordQueryInput{TypeIDs: bugs}, "待处理"},
	} {
		result, err := world.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, test.actor), project.ID, property("status", test.query))
		must(t, err)
		if len(result.Groups) == 0 || result.Groups[0].StatusName != test.want {
			t.Errorf("%s: the status groups are %+v, want the name %q", name, result.Groups, test.want)
		}
	}

	t.Run("board", func(t *testing.T) {
		board, err := world.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
			Name: "已估分的缺陷", Mode: "board", Visibility: "shared", TypeID: "bug",
			Columns: &[]string{"score"},
			Filter:  &viewsmodel.RecordQueryFilter{FieldID: "score", Operator: "is_set"},
			QuickFilters: []viewsmodel.ViewQuickFilter{{ID: "urgent", Name: "紧急",
				Filter: &viewsmodel.RecordQueryFilter{FieldID: "priority", Operator: "eq", Value: json.RawMessage(`"urgent"`)}}},
			Board: &viewsmodel.ProjectBoardViewSettings{
				SwimlaneBy:   &viewsmodel.BoardSwimlaneBy{Property: "assignee"},
				ColumnLimits: []viewsmodel.BoardColumnLimit{{StatusID: "open", Limit: 1}, {StatusID: "closed", Limit: 2}},
			},
		})
		must(t, err)
		if board.Board == nil || len(board.Board.ColumnLimits) != 2 {
			t.Fatalf("missing board limits: %+v", board.Board)
		}
		// Reordering the same limits must not produce a new shared view revision.
		reordered := *board.Board
		reordered.ColumnLimits = slices.Clone(reordered.ColumnLimits)
		slices.Reverse(reordered.ColumnLimits)
		retry := viewsmodel.ProjectViewEditInput{ViewInput: board.ViewInput, Revision: board.SettingsRevision}
		retry.Board = &reordered
		same, err := world.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, board.ID, retry)
		must(t, err)
		if same.Revision != board.Revision || same.SettingsRevision != board.SettingsRevision {
			t.Fatalf("reordered limits changed revision: %+v", same)
		}
		input := property("status", &workitemquery.RecordQueryInput{ViewID: board.ID})
		input.SwimlaneBy = &workitemquery.RecordGroupBy{Property: "assignee"}
		count := func(actor testworld.Actor) workitemquery.RecordGroupResult {
			t.Helper()
			result, err := world.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, input)
			must(t, err)
			return result
		}
		// The last item of each cell must be reachable with the ordinary query filters.
		checkCells := func(actor testworld.Actor, result workitemquery.RecordGroupResult) {
			t.Helper()
			requested := input
			requested.Limit = 1
			for _, cell := range result.Cells {
				requested.Windows = append(requested.Windows, workitemquery.RecordGroupWindow{
					StatusID: cell.StatusID, LaneKey: cell.LaneKey, Offset: int(cell.Count) - 1, Limit: 1,
				})
			}
			board, err := world.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, requested)
			must(t, err)
			if len(board.Windows) != len(result.Cells) || board.Total != result.Total || board.ViewRevision != result.ViewRevision ||
				!slices.Equal(board.ColumnLimits, result.ColumnLimits) {
				t.Fatalf("trimming summaries changed board windows or WIP counts")
			}
			for i, cell := range result.Cells {
				q := *input.Query
				offset := int(cell.Count) - 1
				q.StatusIDs, q.Offset, q.Limit, q.IncludeTotal = []string{cell.StatusID}, &offset, 1, true
				if field := input.SwimlaneBy.FieldID; field != "" {
					q.Filter = &viewsmodel.RecordQueryFilter{FieldID: field, Operator: "is_empty"}
					if cell.LaneKey != nil {
						value, err := json.Marshal(*cell.LaneKey)
						must(t, err)
						q.Filter.Operator, q.Filter.Value = "eq", value
					}
				} else if cell.LaneKey != nil {
					q.AssigneeID = *cell.LaneKey
				} else {
					q.Unassigned = true
				}
				page, err := world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, actor), project.ID, q)
				must(t, err)
				window := board.Windows[i]
				if page.Total == nil || *page.Total != cell.Count || len(page.Items) != 1 || page.ViewRevision != result.ViewRevision ||
					window.Count != cell.Count || window.Offset != offset || len(window.Items) != 1 ||
					len(window.Items[0].Record.Values) != 1 || window.Items[0].Record.Values["score"] == nil ||
					!reflect.DeepEqual(window.Items[0].Record, page.Items[0]) || !reflect.DeepEqual(window.LaneKey, cell.LaneKey) {
					t.Errorf("cell %+v disagrees with page %+v", cell, page)
				}
			}
		}
		got := count(editor)
		lanes := []workitemquery.RecordGroup{{Key: &admin.MemberID, Count: 2}, {Key: &editor.MemberID, Count: 1}, {Count: 2}}
		if !adminFirst {
			lanes[0], lanes[1] = lanes[1], lanes[0]
		}
		if got.Total != 4 || len(got.Groups) != 2 || got.Groups[0].Count != 2 || got.Groups[1].Count != 2 ||
			!reflect.DeepEqual(got.Swimlanes, lanes) || len(got.Cells) != 3 || len(got.ColumnLimits) != 2 ||
			!slices.Contains(got.ColumnLimits, workitemquery.RecordColumnLimit{StatusID: "open", Limit: 1, Count: 2, OverLimit: true}) ||
			!slices.Contains(got.ColumnLimits, workitemquery.RecordColumnLimit{StatusID: "closed", Limit: 2, Count: 2}) {
			t.Fatalf("a second assignee changed the column counts: %+v", got)
		}
		checkCells(editor, got)
		// The first lane has assigned items, but the first column has none.
		input.Limit = 1
		if first := count(editor); !first.HasMore || len(first.Groups) != 1 || len(first.Swimlanes) != 1 || len(first.Cells) != 0 ||
			!slices.Equal(first.ColumnLimits, got.ColumnLimits) {
			t.Fatalf("truncated board lost a warning or exposed an off-screen cell: %+v", first)
		}
		input.Limit = 0
		for _, id := range []string{"owner", "areas", "doubled"} {
			input.SwimlaneBy = &workitemquery.RecordGroupBy{FieldID: id}
			_, err := world.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, input)
			requireDomainError(t, err, http.StatusBadRequest, "invalid_record_group")
		}
		input.SwimlaneBy = &workitemquery.RecordGroupBy{FieldID: "level"}
		web := "web"
		input.Windows = []workitemquery.RecordGroupWindow{{StatusID: "closed", LaneKey: &web, Limit: 1}, {StatusID: "closed", Limit: 1}}
		if hidden := count(editor); hidden.Total != 4 || hidden.Unreadable != 4 || len(hidden.Cells)+len(hidden.Swimlanes) != 0 ||
			len(hidden.Windows) != 2 || hidden.Windows[0].Count+hidden.Windows[1].Count != 0 ||
			len(hidden.Windows[0].Items)+len(hidden.Windows[1].Items) != 0 ||
			!slices.Equal(hidden.ColumnLimits, got.ColumnLimits) {
			t.Fatalf("hidden field became a lane or changed the warnings: %+v", hidden)
		}
		input.Windows = nil
		readable := count(admin)
		if readable.Unreadable != 0 || len(readable.Cells) != 3 || len(readable.Swimlanes) != 2 ||
			readable.Swimlanes[1].Key != nil || readable.Swimlanes[1].Count != 3 {
			t.Fatalf("missing select values were lost: %+v", readable)
		}
		checkCells(admin, readable)
		input.SwimlaneBy = &workitemquery.RecordGroupBy{FieldID: "priority"}
		input.Limit = 2
		if first := count(editor); !first.HasMore || len(first.Cells) != 2 || len(first.Swimlanes) != 2 || first.Swimlanes[1].Count != 3 ||
			!slices.Equal(first.ColumnLimits, got.ColumnLimits) {
			t.Fatalf("cell truncation changed the totals: %+v", first)
		}
		input.Limit = 0
		input.Query.QuickFilterIDs = []string{"urgent"}
		narrowed := count(editor)
		if narrowed.Total != 1 || len(narrowed.Cells) != 1 || narrowed.Cells[0].StatusID != "closed" ||
			!slices.Contains(narrowed.ColumnLimits, workitemquery.RecordColumnLimit{StatusID: "open", Limit: 1}) {
			t.Fatalf("quick filter did not clear the warning: %+v", narrowed)
		}
		checkCells(editor, narrowed)
		input.Query.Filter = positive
		if empty := count(editor); empty.Total != 0 || len(empty.Cells) != 0 || len(empty.ColumnLimits) != 2 ||
			empty.ColumnLimits[0].Count != 0 || empty.ColumnLimits[1].Count != 0 {
			t.Fatalf("formula excluded all items: %+v", empty)
		}
		input.Query.QuickFilterIDs = nil
		if match := count(editor); match.Total != 3 || len(match.Cells) != 2 || len(match.Swimlanes) != 1 || match.Swimlanes[0].Count != 3 {
			t.Fatalf("unexpected formula matches: %+v", match)
		}
		// The audit item is visible only to administrators.
		all, err := world.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
			Name: "各类型看板", Mode: "board", Visibility: "shared",
			Board: &viewsmodel.ProjectBoardViewSettings{ColumnLimits: []viewsmodel.BoardColumnLimit{{StatusID: "open", Limit: 3}}},
		})
		must(t, err)
		input.Query = &workitemquery.RecordQueryInput{ViewID: all.ID, TypeIDs: []string{"bug", "audit"}}
		input.SwimlaneBy = &workitemquery.RecordGroupBy{Property: "assignee"}
		member, owner := count(editor), count(admin)
		if !slices.Equal(member.ColumnLimits, []workitemquery.RecordColumnLimit{{StatusID: "open", Limit: 3, Count: 3}}) ||
			!slices.Equal(owner.ColumnLimits, []workitemquery.RecordColumnLimit{{StatusID: "open", Limit: 3, Count: 4, OverLimit: true}}) {
			t.Fatalf("wrong visible counts: member=%+v admin=%+v", member, owner)
		}
	})

	t.Run("protected board", func(t *testing.T) {
		settings := viewsmodel.ViewInput{
			Name: "分级看板", Mode: "board", TypeID: "bug", Visibility: "shared",
			Board: &viewsmodel.ProjectBoardViewSettings{
				SwimlaneBy:   &viewsmodel.BoardSwimlaneBy{FieldID: "level"},
				ColumnLimits: []viewsmodel.BoardColumnLimit{{StatusID: "open", Limit: 1}},
			},
		}
		_, err := world.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, settings)
		requireDomainError(t, err, http.StatusBadRequest, "project_view_criteria_audience_conflict")
		settings.CriteriaAudience = "project_administrators"
		settings.Access = &viewsmodel.ViewAccessSettings{Mode: "project", Grants: []viewsmodel.ViewAccessGrant{
			{MemberID: editor.MemberID, Role: "collaborator"},
		}}
		saved, err := world.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, settings)
		must(t, err)
		reader := newTestViewsReader(t, db, world)
		visible, err := reader.View(ctx, editor, project.ID, saved.ID)
		must(t, err)
		if !visible.CanEdit || visible.CanQuery || visible.Board == nil || visible.Board.SwimlaneBy != nil ||
			!slices.Equal(visible.Board.ColumnLimits, settings.Board.ColumnLimits) {
			t.Fatalf("unexpected collaborator projection: %+v", visible)
		}
		input := property("status", &workitemquery.RecordQueryInput{ViewID: saved.ID})
		input.Windows = []workitemquery.RecordGroupWindow{{StatusID: "open", Limit: 1}}
		_, err = world.WorkItemQuery.GroupRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, input)
		requireDomainError(t, err, http.StatusForbidden, "project_view_query_forbidden")
		edit := viewsmodel.ProjectViewEditInput{ViewInput: visible.ViewInput, Revision: visible.SettingsRevision}
		edit.Name = "已重命名"
		edit.Board = &viewsmodel.ProjectBoardViewSettings{}
		_, err = world.Views.UpdateView(ctx, viewFixtureActor(t, editor), project.ID, saved.ID, edit)
		requireDomainError(t, err, http.StatusForbidden, "project_view_criteria_forbidden")
		edit.Board = visible.Board
		updated, err := world.Views.UpdateView(ctx, viewFixtureActor(t, editor), project.ID, saved.ID, edit)
		must(t, err)
		owner, err := reader.View(ctx, admin, project.ID, saved.ID)
		must(t, err)
		if !reflect.DeepEqual(updated.Board, visible.Board) || owner.Name != edit.Name || !reflect.DeepEqual(owner.Board, settings.Board) {
			t.Fatalf("rename lost or exposed a protected lane: collaborator=%+v owner=%+v", updated.Board, owner.Board)
		}

		settings.Name = "仅隐藏泳道"
		settings.Board = &viewsmodel.ProjectBoardViewSettings{SwimlaneBy: settings.Board.SwimlaneBy}
		hidden, err := world.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, settings)
		must(t, err)
		visible, err = reader.View(ctx, editor, project.ID, hidden.ID)
		must(t, err)
		if !visible.CanEdit || visible.Board != nil {
			t.Fatalf("expected no visible settings, got %+v", visible.Board)
		}
		edit = viewsmodel.ProjectViewEditInput{ViewInput: visible.ViewInput, Revision: visible.SettingsRevision}
		edit.Name = "隐藏泳道改名"
		edit.Board = &viewsmodel.ProjectBoardViewSettings{}
		updated, err = world.Views.UpdateView(ctx, viewFixtureActor(t, editor), project.ID, hidden.ID, edit)
		must(t, err)
		owner, err = reader.View(ctx, admin, project.ID, hidden.ID)
		must(t, err)
		if updated.Board != nil || owner.Name != edit.Name || !reflect.DeepEqual(owner.Board, settings.Board) {
			t.Fatalf("empty board echo changed the hidden settings: collaborator=%+v owner=%+v", updated.Board, owner.Board)
		}
	})

	offset := 0
	for name, input := range map[string]workitemquery.RecordQueryInput{
		"cursor and offset": {Cursor: "x", Offset: &offset}, "cursor and position": {Cursor: "x", PositionOf: ids["a"]},
		"malformed item": {PositionOf: "a"}, "two assignee conditions": {AssigneeID: editor.MemberID, Unassigned: true},
	} {
		t.Log(name)
		_, err := world.WorkItemQuery.QueryRecords(ctx, viewFixtureWorkItemCaller(t, editor), project.ID, input)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_record_query")
	}

	handler := memberTestHandler(t, world, editor, api.Config{WorkItemQuery: world.WorkItemQuery})
	t.Run("member lanes over HTTP", func(t *testing.T) {
		input := workitemquery.RecordGroupInput{
			GroupBy: workitemquery.RecordGroupBy{Property: "status"}, SwimlaneBy: &workitemquery.RecordGroupBy{Property: "assignee"},
			FieldIDs: &[]string{"score", "level"},
			Windows: []workitemquery.RecordGroupWindow{
				{StatusID: "closed", LaneKey: &editor.MemberID, Limit: 1},
				{StatusID: "closed", LaneKey: &admin.MemberID, Limit: 2},
				{StatusID: "open", Offset: 10, Limit: 1},
				{StatusID: "closed", Limit: 1},
			},
		}
		body, err := json.Marshal(input)
		must(t, err)
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project.ID+"/records:group", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("group returned %d %s", response.Code, response.Body)
		}
		var board workitemquery.RecordGroupResult
		must(t, json.Unmarshal(response.Body.Bytes(), &board))
		pages := board.Windows
		if board.Total != 5 || len(pages) != 4 || len(pages[0].Items) != 1 || len(pages[1].Items) != 2 ||
			pages[2].Count != 3 || pages[2].Offset != 10 || pages[2].Items == nil || len(pages[2].Items) != 0 ||
			pages[3].Count != 0 || pages[3].Items == nil || len(pages[3].Items) != 0 {
			t.Fatalf("unexpected lane sizes or offsets, total %d", board.Total)
		}
		card := pages[0].Items[0]
		if card.Record.ID != ids["a"] || !reflect.DeepEqual(card, pages[1].Items[1]) ||
			len(card.Record.Values) != 1 || string(card.Record.Values["score"]) != "1" ||
			slices.Contains(card.Capabilities.WritableFieldIDs, "level") {
			t.Fatal("shared card or field projection differs between lanes")
		}
	})
	for _, test := range []struct{ path, body, want string }{
		{"group", `{"query":{"typeIds":["bug"]},"groupBy":{"property":"status"}}`, `"total":5,"unreadable":0,"groups":[{"key":"open","count":3,"statusName":"待处理","statusCategory":"todo"},{"key":"closed","count":2,"statusName":"已关闭","statusCategory":"done"}]`},
		{"group", `{"groupBy":{"property":"status"},"windows":[{"statusId":"closed","limit":1}],"fieldIds":[]}`, `"values":{}`},
		{"group", `{"query":{"typeIds":["bug"]},"groupBy":{"fieldId":"labels"},"search":"网关","limit":10}`, `"groups":[{"key":"api 网关","count":1}]}`},
		{"group", `{"query":{"typeIds":["bug"]},"groupBy":{"property":"status"},"swimlaneBy":{"fieldId":"priority"}}`, `"cells":[{"statusId":"open","laneKey":"urgent","count":1}`},
		{"query", `{"offset":4,"positionOf":"` + ids["b"] + `","includeTotal":true}`, `"total":5,"position":3`},
	} {
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project.ID+"/records:"+test.path, strings.NewReader(test.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), test.want) {
			t.Errorf("%s %s returned HTTP %d %s", test.path, test.body, response.Code, response.Body)
		}
	}
}

func TestRecordChangesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "变更")
	must(t, err)
	draft := projectfixture.SampleDefinition()
	draft.Revision = 1
	draft.Types[1].Visibility = "participants"
	release := publishViewFixtureTemplate(t, world, admin, space.ID, draft)
	newProject := func(name string) string {
		t.Helper()
		project, err := createViewFixtureProjectFromTemplate(ctx, world, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
		must(t, err)
		return project.ID
	}
	project, other := newProject("变更"), newProject("另一个项目")
	names := make(map[string]string)
	create := func(kind, name string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: name}, "")
		must(t, err)
		names[record.ID] = name
		return record
	}
	changes := func(actor testworld.Actor, cursor string, ids ...string) (string, workitemquery.RecordChangePage) {
		t.Helper()
		page, err := world.WorkItemQuery.RecordChanges(ctx, viewFixtureWorkItemCaller(t, actor), project, workitemquery.RecordChangeInput{Cursor: cursor, RecordIDs: ids})
		must(t, err)
		var order strings.Builder
		for _, item := range page.Items {
			order.WriteString(names[item.ID])
		}
		return order.String(), page
	}
	want := func(step string, actor testworld.Actor, cursor, want string) workitemquery.RecordChangePage {
		t.Helper()
		got, page := changes(actor, cursor)
		if got != want || page.HasMore || page.Cursor == "" || page.ConfigRevision < 1 {
			t.Errorf("%s: the changes of %s are %q of %+v, want %q", step, actor.MemberID, got, page, want)
		}
		return page
	}

	unpublished, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "未发布", SpaceID: space.ID})
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE projects SET current_config_revision=NULL WHERE (tenant_id,id)=($1,$2)`, admin.TenantID, unpublished.ID)
	must(t, err)
	_, err = world.WorkItemQuery.RecordChanges(ctx, viewFixtureWorkItemCaller(t, admin), unpublished.ID, workitemquery.RecordChangeInput{})
	requireDomainError(t, err, http.StatusConflict, "project_unpublished")

	start := want("no cursor", editor, "", "").Cursor
	adminStart := want("no cursor", admin, "", "").Cursor
	bug := create("bug", "a")
	second := create("bug", "b")
	hidden := create("requirement", "f")
	created := want("creation", editor, start, "ab")
	want("creation", admin, adminStart, "abf")
	if again := want("nothing new", editor, created.Cursor, ""); again.Cursor != created.Cursor {
		t.Error("the cursor moved without a change")
	}

	_, err = world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project, bug.ID, workitemmodel.CreateRecordCommentInput{Body: "看一下"}, "")
	must(t, err)
	commented := want("comment", editor, created.Cursor, "a")
	if commented.Items[0].WorkItemRevision != created.Items[0].WorkItemRevision {
		t.Error("a comment changed the revision of the fields")
	}
	title := "新标题"
	_, err = world.WorkItems.UpdateRecord(ctx, workItemActorForAPITest(t, admin), project, bug.ID, workitemtx.UpdateRecordTxInput{Revision: bug.Revision, Title: &title})
	must(t, err)
	updated := want("title", editor, commented.Cursor, "a")
	if updated.Items[0].WorkItemRevision == commented.Items[0].WorkItemRevision {
		t.Error("a new title kept the revision")
	}
	want("both changes", editor, start, "ba")

	adminBeforeComment := want("before comment", admin, "", "").Cursor
	_, err = world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project, hidden.ID, workitemmodel.CreateRecordCommentInput{Body: "内部"}, "")
	must(t, err)
	unseen := want("hidden item", editor, updated.Cursor, "")
	want("hidden item", admin, adminBeforeComment, "f")

	watched := []string{second.ID, hidden.ID, bug.ID}
	if _, page := changes(editor, unseen.Cursor, watched...); !slices.Equal(page.UnavailableIDs, []string{hidden.ID}) {
		t.Errorf("the editor cannot read %v, want only the hidden item", page.UnavailableIDs)
	}
	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project, bug.ID, lifecycleFixtureRevision(t, world, admin, project, bug.ID), true)
	must(t, err)
	got, archived := changes(editor, unseen.Cursor, watched...)
	if got != "" || !slices.Equal(archived.UnavailableIDs, []string{hidden.ID, bug.ID}) {
		t.Errorf("after archiving the changes are %q of %+v", got, archived)
	}
	if _, page := changes(admin, "", watched...); !slices.Equal(page.UnavailableIDs, []string{bug.ID}) {
		t.Errorf("the administrator cannot read %v, want only the archived item", page.UnavailableIDs)
	}

	// Many events about one item fill a page, and one item takes one place.
	flood := func(id string, count int) {
		t.Helper()
		_, err := db.ExecContext(ctx, `WITH stream AS (
			UPDATE event_log_streams SET last_sequence = last_sequence + $4
			WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2) RETURNING last_sequence - $4 AS base
		), events AS (
			INSERT INTO audit_events (id, tenant_id, project_id, actor_member_id, request_id, event_type, resource_type, resource_id, resource_revision, details)
			SELECT gen_random_uuid()::text, $1, $2, $5, 'flood', 'work_item.updated', 'work_item', $3, 1, '{}'::jsonb FROM generate_series(1, $4)
			RETURNING id, event_type, occurred_at
		)
		INSERT INTO event_log_positions (tenant_id, scope_kind, scope_id, stream_sequence, event_id, event_type, occurred_at)
		SELECT $1, 'project', $2, stream.base + row_number() OVER (), events.id, events.event_type, events.occurred_at FROM events CROSS JOIN stream`,
			admin.TenantID, project, id, count, admin.MemberID)
		must(t, err)
	}
	flood(second.ID, 1001)
	got, first := changes(editor, archived.Cursor)
	if got != "b" || !first.HasMore {
		t.Errorf("the first page is %q of %+v", got, first)
	}
	if rest := want("rest", editor, first.Cursor, "b"); rest.Cursor == first.Cursor {
		t.Error("the last page kept the cursor")
	}
	beforeHidden := want("flood", editor, "", "").Cursor
	flood(hidden.ID, 1001)
	hiddenPage := want("hidden lookahead", editor, beforeHidden, "")
	flood(second.ID, 1)
	latest := want("after hidden page", editor, hiddenPage.Cursor, "b").Cursor
	want("current", editor, latest, "")

	flood(second.ID, 20_000)
	want20k, _ := changes(editor, latest)
	if want20k != "b" {
		t.Errorf("a cursor at the limit returned %q", want20k)
	}
	// A restore can change the event at a previously issued position.
	_, err = db.ExecContext(ctx, `UPDATE event_log_positions SET event_id=gen_random_uuid()::text
		WHERE (tenant_id,scope_kind,scope_id)=($1,'project',$2) AND stream_sequence=(
			SELECT last_sequence-20000 FROM event_log_streams WHERE (tenant_id,scope_kind,scope_id)=($1,'project',$2))`,
		admin.TenantID, project)
	must(t, err)
	for name, test := range map[string]struct {
		project, cursor string
		status          int
		code            string
		ids             []string
	}{
		"far behind":       {project, first.Cursor, http.StatusGone, "record_change_cursor_expired", nil},
		"unknown event":    {project, latest, http.StatusGone, "record_change_cursor_expired", nil},
		"other reader":     {project, adminStart, http.StatusBadRequest, "invalid_cursor", nil},
		"other project":    {other, latest, http.StatusBadRequest, "invalid_cursor", nil},
		"not a cursor":     {project, "next", http.StatusBadRequest, "invalid_cursor", nil},
		"unknown project":  {"missing", "", http.StatusNotFound, "project_not_found", nil},
		"not an item":      {project, "", http.StatusBadRequest, "invalid_record_changes", []string{"b"}},
		"an item repeated": {project, "", http.StatusBadRequest, "invalid_record_changes", []string{second.ID, second.ID}},
	} {
		_, err := world.WorkItemQuery.RecordChanges(ctx, viewFixtureWorkItemCaller(t, editor), test.project, workitemquery.RecordChangeInput{Cursor: test.cursor, RecordIDs: test.ids})
		if public, ok := errs.As(err); !ok || public.Status != test.status || public.Code != test.code {
			t.Errorf("%s: got %v, want %s (%d)", name, err, test.code, test.status)
		}
	}

	handler := memberTestHandler(t, world, editor, api.Config{WorkItemQuery: world.WorkItemQuery})
	for body, status := range map[string]int{
		`{}`:                                http.StatusOK,
		`{"cursor":null}`:                   http.StatusBadRequest,
		`{"recordIds":null}`:                http.StatusBadRequest,
		`{"since":"now"}`:                   http.StatusBadRequest,
		`{"cursor":"` + first.Cursor + `"}`: http.StatusGone,
	} {
		request := httptest.NewRequest(http.MethodPost, "/open/v1/projects/"+project+"/records:changes", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != status {
			t.Errorf("the body %s returned HTTP %d %s, want %d", body, response.Code, response.Body, status)
		}
	}
}

type recordBatchWorld struct {
	*projectfixture.World
	db            *sql.DB
	project       string
	revision      int64
	owner, editor testworld.Actor
}

func newRecordBatchWorld(t *testing.T) recordBatchWorld {
	t.Helper()
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	w := recordBatchWorld{World: projectfixture.New(db), db: db,
		owner:  testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID},
		editor: testworld.Actor{TenantID: schema.DemoTenantID, MemberID: "zhou"}}
	project, err := createAPITestProjectInOwnSpace(t, w.World, w.owner, configmodel.CreateProjectInput{Name: "后台批量修改", TemplateID: "software"})
	must(t, err)
	w.project = project.ID
	_, err = w.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, w.owner), project.ID, w.editor.MemberID, "editor")
	must(t, err)
	must(t, w.BootstrapTenantAdmin(ctx, w.owner.TenantID, w.owner.MemberID))
	config, err := w.Definition.Config(ctx, definitionActorForAPITest(t, w.owner), project.ID)
	must(t, err)
	w.revision = config.Revision
	return w
}

func (w recordBatchWorld) items(t *testing.T, reader testworld.Actor, count int) []workitemmodel.WorkItemBatchItem {
	t.Helper()
	items := make([]workitemmodel.WorkItemBatchItem, 0, count)
	for range count {
		record, err := createAPITestRecord(t, w.WorkItems, t.Context(), w.owner, w.project, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "批量目标"}, "")
		must(t, err)
		items = append(items, w.item(t, reader, record.ID))
	}
	return items
}

// item reads the revision as the member who submits it, because it depends on
// what the reader can see.
func (w recordBatchWorld) item(t *testing.T, reader testworld.Actor, id string) workitemmodel.WorkItemBatchItem {
	t.Helper()
	return workitemmodel.WorkItemBatchItem{ID: id, Revision: lifecycleFixtureRevision(t, w.World, reader, w.project, id)}
}

func (w recordBatchWorld) create(t *testing.T, actor testworld.Actor, input workitembiz.RecordBatchInput) (workitembiz.RecordBatch, error) {
	t.Helper()
	input.ExpectedConfigRevision = w.revision
	return w.WorkItems.CreateRecordBatch(t.Context(), workItemActorForAPITest(t, actor), w.project, input)
}

func (w recordBatchWorld) start(t *testing.T, actor testworld.Actor, input workitembiz.RecordBatchInput) workitembiz.RecordBatch {
	t.Helper()
	batch, err := w.create(t, actor, input)
	must(t, err)
	if batch.Status != workitemmodel.RecordBatchQueued || batch.TotalItems != len(input.Items) || batch.ChangedItems+batch.RejectedItems != 0 ||
		batch.FinishedAt != nil || batch.ExpiresAt.Sub(batch.CreatedAt) != 24*time.Hour {
		t.Fatalf("unexpected new batch: %+v", batch)
	}
	return batch
}

func (w recordBatchWorld) run(t *testing.T) {
	t.Helper()
	if worked, err := w.WorkItems.RunNextRecordBatch(t.Context()); err != nil || !worked {
		t.Fatalf("no batch ran: %v", err)
	}
}

func (w recordBatchWorld) get(t *testing.T, actor testworld.Actor, id string) (workitembiz.RecordBatch, map[string]string) {
	t.Helper()
	batch, err := w.WorkItems.RecordBatch(t.Context(), workItemActorForAPITest(t, actor), w.project, id)
	must(t, err)
	list, err := w.WorkItems.RecordBatchRejections(t.Context(), workItemActorForAPITest(t, actor), w.project, id)
	must(t, err)
	codes := make(map[string]string, len(list.Items))
	for _, item := range list.Items {
		if item.Message == "" {
			t.Errorf("rejection without a message: %+v", item)
		}
		codes[item.ID] = item.Code
	}
	if len(codes) != batch.RejectedItems {
		t.Fatalf("batch counts %d rejections and lists %v", batch.RejectedItems, codes)
	}
	return batch, codes
}

func (w recordBatchWorld) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	must(t, w.db.QueryRowContext(t.Context(), query, args...).Scan(&count))
	return count
}

func (w recordBatchWorld) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	_, err := w.db.ExecContext(t.Context(), statement, args...)
	must(t, err)
}

const batchDueDate = "2027-01-29"

func (w recordBatchWorld) due(t *testing.T) int {
	t.Helper()
	return w.count(t, `SELECT count(*) FROM records WHERE project_id=$1 AND planned_due_date=$2::date`, w.project, batchDueDate)
}

func TestRecordBatchChangesEveryItemItCanOnPostgres(t *testing.T) {
	w := newRecordBatchWorld(t)
	items := w.items(t, w.editor, 107)
	edited, gone, title := items[3], items[60], "刚刚改过"
	_, err := w.WorkItems.UpdateWorkItem(t.Context(), workItemActorForAPITest(t, w.editor), w.project, edited.ID,
		workitembiz.UpdateWorkItemInput{Revision: edited.Revision, Title: &title})
	must(t, err)
	must(t, w.WorkItems.DeleteRecord(t.Context(), workItemActorForAPITest(t, w.owner), w.project, gone.ID, w.item(t, w.owner, gone.ID).Revision))

	input := workitembiz.RecordBatchInput{Action: workitembiz.RecordBatchUpdate, Items: items,
		RecordBatchChanges: workitembiz.RecordBatchChanges{Schedule: &workitemmodel.Schedule{DueDate: batchDueDate}}}
	batch := w.start(t, w.editor, input)
	w.run(t)
	done, codes := w.get(t, w.editor, batch.ID)
	if done.Status != workitemmodel.RecordBatchCompleted || done.FinishedAt == nil || done.ChangedItems != 105 ||
		len(codes) != 2 || codes[edited.ID] != "stale_revision" || codes[gone.ID] != "record_not_found" {
		t.Fatalf("unexpected result: %+v %v", done, codes)
	}
	if due := w.due(t); due != 105 {
		t.Fatalf("%d items have the new date", due)
	}
	if events := w.count(t, `SELECT count(*) FROM audit_events WHERE project_id=$1 AND actor_member_id=$2 AND request_id=$3
		AND event_type='work_item.schedule_changed'`, w.project, w.editor.MemberID, batch.ID); events != 105 {
		t.Fatalf("%d changes are audited for the member and the batch", events)
	}
	if leases := w.count(t, `SELECT count(*) FROM background_job_leases WHERE queue_kind='record_batch'`); leases != 0 {
		t.Fatalf("%d leases are left", leases)
	}

	// The same request again changes nothing.
	again := w.start(t, w.editor, input)
	w.run(t)
	if repeated, _ := w.get(t, w.editor, again.ID); repeated.ChangedItems != 0 || repeated.RejectedItems != 107 || repeated.Status != workitemmodel.RecordBatchCompleted {
		t.Fatalf("a repeated batch changed items: %+v", repeated)
	}
	if worked, err := w.WorkItems.RunNextRecordBatch(t.Context()); worked || err != nil {
		t.Fatalf("a finished batch ran again: %v", err)
	}

	moved := w.start(t, w.editor, workitembiz.RecordBatchInput{Action: workitembiz.RecordBatchTransition, Items: []workitemmodel.WorkItemBatchItem{w.item(t, w.editor, items[0].ID)},
		RecordBatchChanges: workitembiz.RecordBatchChanges{Status: "no-such-status"}})
	w.run(t)
	if result, codes := w.get(t, w.editor, moved.ID); result.Status != workitemmodel.RecordBatchCompleted || codes[items[0].ID] == "" {
		t.Fatalf("an impossible transition was not rejected: %+v %v", result, codes)
	}
}

func TestRecordBatchRemovesDependentItemsFirstOnPostgres(t *testing.T) {
	w := newRecordBatchWorld(t)
	family := func() []workitemmodel.WorkItemBatchItem {
		parent, err := createAPITestRecord(t, w.WorkItems, t.Context(), w.owner, w.project, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "母工作项"}, "")
		must(t, err)
		pack, err := w.Planning.ApplyTaskTemplate(t.Context(), planningActorForAPITest(t, w.owner), w.project, parent.ID, "requirement_delivery", planningbiz.ApplyTaskTemplateInput{})
		must(t, err)
		return []workitemmodel.WorkItemBatchItem{w.item(t, w.owner, parent.ID), w.item(t, w.owner, pack.Items[0].ID), w.item(t, w.owner, pack.Items[1].ID)}
	}
	// The parent and its subtasks are submitted in the wrong order and end up
	// in different groups.
	whole, blocked := family(), family()
	items := append(slices.Clone(whole), blocked[0])
	items = append(items, w.items(t, w.owner, 52)...)
	items = append(items, blocked[2])
	for _, action := range []string{workitembiz.RecordBatchArchive, workitembiz.RecordBatchDelete} {
		if action == workitembiz.RecordBatchDelete {
			whole, blocked = family(), family()
			items = append(slices.Clone(whole), blocked[0], blocked[2])
		}
		batch := w.start(t, w.owner, workitembiz.RecordBatchInput{Action: action, Items: items})
		w.run(t)
		done, codes := w.get(t, w.owner, batch.ID)
		if done.Status != workitemmodel.RecordBatchCompleted || done.ChangedItems != len(items)-1 || len(codes) != 1 || codes[blocked[0].ID] == "" {
			t.Fatalf("%s: unexpected result: %+v %v", action, done, codes)
		}
		ids := make([]string, len(items))
		for i, item := range items {
			ids[i] = item.ID
		}
		if removed := w.count(t, `SELECT count(*) FROM records WHERE project_id=$1 AND id=ANY($2::uuid[])
			AND CASE WHEN $3='delete' THEN deleted_at ELSE archived_at END IS NOT NULL`, w.project, ids, action); removed != len(items)-1 {
			t.Fatalf("%s: %d items are gone", action, removed)
		}
	}
}

func TestRecordBatchBelongsToItsMemberOnPostgres(t *testing.T) {
	w := newRecordBatchWorld(t)
	items := w.items(t, w.editor, 2)
	input := workitembiz.RecordBatchInput{Action: workitembiz.RecordBatchUpdate, Items: items,
		RecordBatchChanges: workitembiz.RecordBatchChanges{Schedule: &workitemmodel.Schedule{DueDate: batchDueDate}}}
	viewer := testworld.Actor{TenantID: w.owner.TenantID, MemberID: "lin"}
	_, err := w.create(t, viewer, input)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = w.Definition.SetProjectMember(t.Context(), definitionActorForAPITest(t, w.owner), w.project, viewer.MemberID, "viewer")
	must(t, err)
	_, err = w.create(t, viewer, input)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")

	for name, wrong := range map[string]workitembiz.RecordBatchInput{
		"no change":          {Action: workitembiz.RecordBatchUpdate, Items: items},
		"unknown action":     {Action: "restore", Items: items},
		"no item":            {Action: workitembiz.RecordBatchArchive},
		"repeated item":      {Action: workitembiz.RecordBatchArchive, Items: []workitemmodel.WorkItemBatchItem{items[0], items[0]}},
		"changes to archive": {Action: workitembiz.RecordBatchArchive, Items: items, RecordBatchChanges: input.RecordBatchChanges},
		"no status":          {Action: workitembiz.RecordBatchTransition, Items: items},
		"update with status": {Action: workitembiz.RecordBatchUpdate, Items: items, RecordBatchChanges: workitembiz.RecordBatchChanges{AssigneeIDs: &workitemmodel.RecordBatchAssigneeChange{Set: []string{}}, Status: "done"}},
	} {
		if _, err := w.create(t, w.editor, wrong); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	stale := w
	stale.revision++
	_, err = stale.create(t, w.editor, input)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")

	first := w.start(t, w.editor, input)
	second, third := w.start(t, w.editor, input), w.start(t, w.editor, input)
	_, err = w.create(t, w.editor, input)
	requireDomainError(t, err, http.StatusConflict, "record_batch_busy")
	_, err = w.WorkItems.RecordBatch(t.Context(), workItemActorForAPITest(t, w.owner), w.project, first.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_batch_not_found")
	_, err = w.WorkItems.CancelRecordBatch(t.Context(), workItemActorForAPITest(t, w.owner), w.project, first.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_batch_not_found")
	list, err := w.WorkItems.RecordBatches(t.Context(), workItemActorForAPITest(t, w.editor), w.project)
	must(t, err)
	if len(list.Items) != 3 || list.Items[0].ID != third.ID || list.Items[2].ID != first.ID {
		t.Fatalf("unexpected list: %+v", list)
	}
	if list, err = w.WorkItems.RecordBatches(t.Context(), workItemActorForAPITest(t, w.owner), w.project); err != nil || len(list.Items) != 0 {
		t.Fatalf("batches of another member are listed: %+v %v", list, err)
	}

	for range 2 {
		canceled, err := w.WorkItems.CancelRecordBatch(t.Context(), workItemActorForAPITest(t, w.editor), w.project, first.ID)
		must(t, err)
		if canceled.Status != workitemmodel.RecordBatchCanceled || canceled.FinishedAt == nil {
			t.Fatalf("batch was not canceled: %+v", canceled)
		}
	}
	// A member who lost access changes nothing more, and the batch says why.
	w.exec(t, `DELETE FROM project_members WHERE project_id=$1 AND member_id=$2`, w.project, w.editor.MemberID)
	w.run(t)
	w.exec(t, `UPDATE record_batches SET expires_at=created_at+interval '1 microsecond' WHERE id=$1::uuid`, third.ID)
	if worked, err := w.WorkItems.RunNextRecordBatch(t.Context()); worked || err != nil {
		t.Fatalf("an expired batch ran: %v", err)
	}
	if due := w.due(t); due != 0 {
		t.Fatalf("%d items changed", due)
	}
	if failed := w.count(t, `SELECT count(*) FROM record_batches WHERE id=$1::uuid AND status='failed' AND error_code='project_not_found'`, second.ID); failed != 1 {
		t.Fatal("the batch of a removed member did not fail")
	}
	removed, err := w.WorkItems.CleanupExpiredRecordBatches(t.Context())
	must(t, err)
	if left := w.count(t, `SELECT count(*) FROM record_batches`); removed != 1 || left != 2 {
		t.Fatalf("cleanup removed %d batches and left %d", removed, left)
	}
}

func TestRecordBatchKeepsItsProgressAfterFailuresOnPostgres(t *testing.T) {
	w := newRecordBatchWorld(t)
	items := w.items(t, w.editor, 60)
	batch := w.start(t, w.editor, workitembiz.RecordBatchInput{Action: workitembiz.RecordBatchUpdate, Items: items,
		RecordBatchChanges: workitembiz.RecordBatchChanges{Schedule: &workitemmodel.Schedule{DueDate: batchDueDate}}})
	// The database refuses one item of the second group.
	w.exec(t, `CREATE FUNCTION refuse_batch_item() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'broken'; END $$`)
	w.exec(t, `CREATE TRIGGER refuse_batch_item BEFORE UPDATE ON records FOR EACH ROW WHEN (NEW.id='`+items[55].ID+`'::uuid) EXECUTE FUNCTION refuse_batch_item()`)
	attempts := 0
	for ; attempts < 10; attempts++ {
		w.exec(t, `UPDATE background_job_leases SET available_at=now() WHERE queue_kind='record_batch'`)
		worked, err := w.WorkItems.RunNextRecordBatch(t.Context())
		if !worked && err == nil {
			break
		}
		if due := w.due(t); due != 50 {
			t.Fatalf("attempt %d left %d changed items", attempts, due)
		}
		if running := w.count(t, `SELECT count(*) FROM record_batches WHERE status='running'`); running != 0 {
			t.Fatalf("attempt %d holds a place while the batch waits", attempts)
		}
	}
	failed, codes := w.get(t, w.editor, batch.ID)
	if failed.Status != workitemmodel.RecordBatchFailed || failed.ErrorCode != "record_batch_failed" || failed.ChangedItems != 50 || len(codes) != 0 || attempts > 4 {
		t.Fatalf("unexpected result after %d attempts: %+v %v", attempts, failed, codes)
	}
}

func TestRecordBatchCancelRollsTheCurrentGroupBackOnPostgres(t *testing.T) {
	w := newRecordBatchWorld(t)
	items := w.items(t, w.editor, 60)
	batch := w.start(t, w.editor, workitembiz.RecordBatchInput{Action: workitembiz.RecordBatchUpdate, Items: items,
		RecordBatchChanges: workitembiz.RecordBatchChanges{Schedule: &workitemmodel.Schedule{DueDate: batchDueDate}}})
	// The second group waits in the middle of its changes.
	w.exec(t, `CREATE FUNCTION hold_batch_item() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(74123); RETURN NEW; END $$`)
	w.exec(t, `CREATE TRIGGER hold_batch_item BEFORE UPDATE ON records FOR EACH ROW WHEN (NEW.id='`+items[55].ID+`'::uuid) EXECUTE FUNCTION hold_batch_item()`)
	hold, err := w.db.BeginTx(t.Context(), nil)
	must(t, err)
	defer func() { _ = hold.Rollback() }()
	_, err = hold.ExecContext(t.Context(), `SELECT pg_advisory_xact_lock(74123)`)
	must(t, err)
	ran := make(chan error, 1)
	go func() {
		_, err := w.WorkItems.RunNextRecordBatch(t.Context())
		ran <- err
	}()
	for deadline := time.Now().Add(30 * time.Second); w.count(t, `SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND objid=74123 AND NOT granted`) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the second group did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
	canceled, err := w.WorkItems.CancelRecordBatch(t.Context(), workItemActorForAPITest(t, w.editor), w.project, batch.ID)
	must(t, err)
	must(t, hold.Rollback())
	must(t, <-ran)
	after, _ := w.get(t, w.editor, batch.ID)
	if due := w.due(t); canceled.Status != workitemmodel.RecordBatchCanceled || canceled.ChangedItems != 50 || after.Status != canceled.Status || after.ChangedItems != 50 || due != 50 {
		t.Fatalf("%d items changed: %+v, later %+v", due, canceled, after)
	}
}

func TestMyWorkByDueDateOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	newProject := func(name string, definition configmodel.ProjectDefinition) string {
		t.Helper()
		project := newSearchAcceptanceProject(t, world, admin, name, definition)
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
		must(t, err)
		return project.ID
	}
	plain, nodes := newProject("我的工作 普通流程", projectfixture.SampleDefinition()), newProject("我的工作 节点流程", projectfixture.NodeFlowDefinition())
	create := func(projectID, typeID, title, due string, assignee, lead bool) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title}
		if due != "" {
			input.Schedule = &workitemmodel.Schedule{DueDate: due}
		}
		if assignee {
			input.AssigneeIDs = []string{member.MemberID}
		}
		if lead {
			input.RoleAssignments = map[string][]string{"lead": {member.MemberID}}
		}
		record, err := createAPITestRecord(t, world.WorkItems, ctx, admin, projectID, input, "")
		must(t, err)
		return record
	}
	create(plain, "bug", "五号甲", "2031-01-05", true, false)
	create(plain, "bug", "五号乙", "2031-01-05", true, false)
	create(plain, "bug", "没有日期", "", true, false)
	create(plain, "bug", "别人的", "2031-01-01", false, false)
	done := create(plain, "bug", "已完成", "2031-01-03", true, false)
	closed := "closed"
	_, err := updateAPITestRecord(t, world.WorkItems, ctx, admin, plain, done.ID, workitemtx.UpdateRecordTxInput{Revision: done.Revision, Status: &closed})
	must(t, err)
	both := create(nodes, "delivery", "两个原因", "2031-01-02", true, true)
	node := create(nodes, "delivery", "节点有日期", "2031-01-10", false, true)
	schedule := func(recordID, intakeDue string) {
		t.Helper()
		_, err := world.Planning.UpdateRecordPlan(ctx, planningActorForAPITest(t, admin), nodes, recordID, planningmodel.UpdateRecordPlanInput{
			RecordRevision:   automationPlanRootRevision(t, world, admin, nodes, recordID),
			SettingsRevision: automationPlanSettingsRevision(t, world, admin, nodes, recordID),
			RecordPlanSettings: planningmodel.RecordPlanSettings{NodeSchedules: []planningmodel.RecordPlanNodeSchedule{
				{NodeID: "intake", Schedule: planningmodel.Schedule{DueDate: intakeDue}}, {NodeID: "ship", Schedule: planningmodel.Schedule{DueDate: "2031-01-01"}},
			}},
		})
		must(t, err)
	}
	schedule(node.ID, "2031-01-04")

	type row struct{ title, due, status, category string }
	read := func(query workitemmodel.MyWorkQuery, summary workitemmodel.MyWorkSummary) ([]row, []workitemmodel.MyWorkDueDate, map[string][]workitemmodel.MyWorkReason) {
		t.Helper()
		var rows []row
		var dates []workitemmodel.MyWorkDueDate
		reasons := map[string][]workitemmodel.MyWorkReason{}
		for query.Limit = 2; ; {
			page, err := world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, member), query)
			must(t, err)
			if query.Cursor == "" {
				dates = page.DueDates
				if page.Summary == nil || *page.Summary != summary {
					t.Fatalf("summary = %+v, want %+v", page.Summary, summary)
				}
			} else if page.DueDates != nil || page.Summary != nil {
				t.Fatalf("a later page repeats counts: %+v %+v", page.DueDates, page.Summary)
			}
			for _, item := range page.Items {
				rows = append(rows, row{item.Record.Title, item.DueDate, item.StatusName, item.StatusCategory})
				reasons[item.Record.Title] = item.Reasons
				if item.Record.WorkItemRevision == "" {
					t.Fatalf("%s has no revision", item.Record.Title)
				}
			}
			if page.NextCursor == "" {
				return rows, dates, reasons
			}
			query.Cursor = page.NextCursor
		}
	}
	rows, dates, reasons := read(workitemmodel.MyWorkQuery{ByDueDate: true, IncludeCompleted: true}, workitemmodel.MyWorkSummary{InProgress: 5, WaitingForMe: 2})
	byTitle := map[string]row{}
	var titles []string
	for _, item := range rows {
		byTitle[item.title] = item
		titles = append(titles, item.title)
	}
	if len(titles) >= 5 && titles[3] == "五号乙" {
		titles[3], titles[4] = titles[4], titles[3]
	}
	if want := []string{"两个原因", "已完成", "节点有日期", "五号甲", "五号乙", "没有日期"}; !reflect.DeepEqual(titles, want) {
		t.Fatalf("order = %v, want %v", titles, want)
	}
	if want := []workitemmodel.MyWorkDueDate{{DueDate: "2031-01-02", Count: 1}, {DueDate: "2031-01-03", Count: 1}, {DueDate: "2031-01-04", Count: 1},
		{DueDate: "2031-01-05", Count: 2}, {Count: 1}}; !reflect.DeepEqual(dates, want) {
		t.Fatalf("dates = %+v, want %+v", dates, want)
	}
	if done := byTitle["已完成"]; done.category != "done" || done.status == "" {
		t.Fatalf("completed item = %+v", done)
	}
	assignee := func(due string) workitemmodel.MyWorkReason {
		return workitemmodel.MyWorkReason{Kind: workitemmodel.MyWorkReasonAssignee, HandlingState: workitemmodel.MyWorkInProgress, DueDate: due}
	}
	intake := func(due string) workitemmodel.MyWorkReason {
		return workitemmodel.MyWorkReason{Kind: workitemmodel.MyWorkReasonNode, HandlingState: workitemmodel.MyWorkWaitingForMe, NodeID: "intake", NodeName: "受理", DueDate: due}
	}
	for title, want := range map[string][]workitemmodel.MyWorkReason{
		"两个原因": {assignee("2031-01-02"), intake("2031-01-02")}, "节点有日期": {intake("2031-01-04")}, "没有日期": {assignee("")},
	} {
		if !reflect.DeepEqual(reasons[title], want) {
			t.Errorf("reasons of %s = %+v, want %+v", title, reasons[title], want)
		}
	}

	openSummary := workitemmodel.MyWorkSummary{InProgress: 4, WaitingForMe: 2}
	open, dates, _ := read(workitemmodel.MyWorkQuery{ByDueDate: true}, openSummary)
	if len(open) != 5 || len(dates) != 4 {
		t.Fatalf("completed work is not left out: %+v %+v", open, dates)
	}
	byProject, dates, _ := read(workitemmodel.MyWorkQuery{}, openSummary)
	if len(byProject) != 5 || dates != nil {
		t.Fatalf("project order = %+v %+v", byProject, dates)
	}

	schedule(both.ID, "2031-01-06")
	waiting := workitemmodel.MyWorkQuery{ByDueDate: true, HandlingStates: []string{workitemmodel.MyWorkWaitingForMe}}
	rows, dates, reasons = read(waiting, openSummary)
	if len(rows) != 2 || rows[0].title != "节点有日期" || rows[1].title != "两个原因" || rows[1].due != "2031-01-06" ||
		!slices.Equal(reasons["两个原因"], []workitemmodel.MyWorkReason{intake("2031-01-06")}) ||
		!slices.Equal(dates, []workitemmodel.MyWorkDueDate{{DueDate: "2031-01-04", Count: 1}, {DueDate: "2031-01-06", Count: 1}}) {
		t.Fatalf("matching node dates = %+v, reasons = %+v, counts = %+v", rows, reasons, dates)
	}
	rows, dates, reasons = read(workitemmodel.MyWorkQuery{ByDueDate: true, DueDateFrom: "2031-01-06", DueDateTo: "2031-01-06"},
		workitemmodel.MyWorkSummary{WaitingForMe: 1})
	if len(rows) != 1 || rows[0].title != "两个原因" || !slices.Equal(reasons["两个原因"], []workitemmodel.MyWorkReason{intake("2031-01-06")}) ||
		!slices.Equal(dates, []workitemmodel.MyWorkDueDate{{DueDate: "2031-01-06", Count: 1}}) {
		t.Fatalf("date range = %+v, reasons = %+v, counts = %+v", rows, reasons, dates)
	}
	rows, dates, _ = read(workitemmodel.MyWorkQuery{ByDueDate: true, ProjectIDs: []string{plain}, DueDateFrom: "2031-01-05"},
		workitemmodel.MyWorkSummary{InProgress: 2})
	if len(rows) != 2 || !slices.Equal(dates, []workitemmodel.MyWorkDueDate{{DueDate: "2031-01-05", Count: 2}}) {
		t.Fatalf("project filter = %+v, counts = %+v", rows, dates)
	}
	rows, dates, _ = read(workitemmodel.MyWorkQuery{ByDueDate: true, ProjectIDs: []string{plain}, TypeIDs: []string{"delivery"}}, workitemmodel.MyWorkSummary{})
	if len(rows) != 0 || len(dates) != 0 {
		t.Fatalf("type outside the selected project: %+v, counts = %+v", rows, dates)
	}

	first, err := world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, member), workitemmodel.MyWorkQuery{Limit: 1})
	must(t, err)
	for _, changed := range []workitemmodel.MyWorkQuery{
		{ByDueDate: true}, {IncludeCompleted: true}, {ProjectIDs: []string{plain}}, {TypeIDs: []string{"delivery"}},
		{DueDateFrom: "2031-01-01"}, {DueDateTo: "2031-01-31"}, {HandlingStates: waiting.HandlingStates},
	} {
		changed.Cursor = first.NextCursor
		_, err = world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, member), changed)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	}
	_, err = world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, admin), workitemmodel.MyWorkQuery{Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	yearZero := base64.RawURLEncoding.EncodeToString([]byte(`["0000-01-01","` + first.Items[0].Project.ID + `","` + first.Items[0].Record.ID + `"]`))
	_, err = world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, member), workitemmodel.MyWorkQuery{ByDueDate: true, Cursor: yearZero})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")

	restricted := projectfixture.NodeFlowDefinition()
	restricted.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{Transition: &configmodel.WorkItemActionRule{RoleIDs: []string{"qa"}}}
	guarded := newProject("节点需要验证人权限", restricted)
	create(guarded, "delivery", "仅负责事项", "2031-01-10", true, true)
	create(guarded, "delivery", "无节点权限", "2031-01-11", false, true)
	rows, dates, reasons = read(workitemmodel.MyWorkQuery{ByDueDate: true, ProjectIDs: []string{guarded}},
		workitemmodel.MyWorkSummary{InProgress: 1})
	if len(rows) != 1 || !slices.Equal(reasons["仅负责事项"], []workitemmodel.MyWorkReason{assignee("2031-01-10")}) ||
		!slices.Equal(dates, []workitemmodel.MyWorkDueDate{{DueDate: "2031-01-10", Count: 1}}) {
		t.Fatalf("transition rules changed plain work or exposed a node: %+v %+v", reasons, dates)
	}
}

func TestMyWorkNodeHandlingOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	second := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	project := newSearchAcceptanceProject(t, world, admin, "并行节点待办", projectfixture.NodeFlowDefinition())
	setRole := func(member testworld.Actor, role string) {
		t.Helper()
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, role)
		must(t, err)
	}
	setRole(first, "editor")
	setRole(second, "editor")
	item, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "delivery", Title: "实施与会签",
		RoleAssignments: map[string][]string{"lead": {admin.MemberID}, "developer": {first.MemberID}, "qa": {first.MemberID, second.MemberID}},
	}, "")
	must(t, err)
	act := func(member testworld.Actor, nodeID string, input workitemmodel.RecordNodeActionInput) {
		t.Helper()
		input.Revision = batchNodeActionFixtureRevision(t, world, member, project.ID, item.ID, nodeID)
		_, err := world.Nodes.ActOnRecordNode(ctx, workItemActorForAPITest(t, member), project.ID, item.ID, nodeID, input)
		must(t, err)
	}
	openBranches := func(attempt int) {
		t.Helper()
		act(admin, "intake", workitemmodel.RecordNodeActionInput{Attempt: attempt, Action: "confirm", Values: map[string]json.RawMessage{"extended": json.RawMessage("true")}})
	}
	actor := workItemActorForAPITest(t, first)
	submit := func(key string) workitemmodel.RecordNodeIntentReceipt {
		t.Helper()
		flow, err := world.WorkItems.RecordNodeSubmissionFlow(ctx, actor, project.ID, item.ID)
		must(t, err)
		node := requireNodeState(t, flow, "verify", "active")
		receipt, err := world.WorkItems.EnqueueRecordNodeIntent(ctx, actor, project.ID, item.ID, "verify", key,
			workitemmodel.RecordNodeActionInput{Revision: node.SubmissionRevision, Attempt: node.Attempt, Action: "confirm"})
		must(t, err)
		return receipt
	}
	check := func(member testworld.Actor, build, verify string, want workitemmodel.MyWorkSummary) {
		t.Helper()
		page, err := world.WorkItemProjects.MyWork(ctx, workItemActorForAPITest(t, member), workitemmodel.MyWorkQuery{
			ProjectIDs: []string{project.ID}, ByDueDate: true,
		})
		must(t, err)
		if page.Summary == nil || *page.Summary != want {
			t.Fatalf("%s summary = %+v, want %+v", member.MemberID, page.Summary, want)
		}
		if build == "" && verify == "" {
			if len(page.Items) != 0 || len(page.DueDates) != 0 {
				t.Fatalf("lost node access still contributes to work: %+v", page)
			}
			return
		}
		if len(page.Items) != 1 || page.Items[0].Record.ID != item.ID || !slices.Equal(page.DueDates, []workitemmodel.MyWorkDueDate{{Count: 1}}) {
			t.Fatalf("expected one undated item: %+v", page)
		}
		reasons := page.Items[0].Reasons
		if build != "" {
			if len(reasons) != 2 || reasons[0].NodeID != "build" || reasons[0].HandlingState != build {
				t.Fatalf("build should be %s: %+v", build, reasons)
			}
			reasons = reasons[1:]
		}
		if len(reasons) != 1 || reasons[0].NodeID != "verify" || reasons[0].HandlingState != verify {
			t.Fatalf("verify should be %s: %+v", verify, reasons)
		}
	}

	const mine, others = workitemmodel.MyWorkWaitingForMe, workitemmodel.MyWorkWaitingForOthers
	one := workitemmodel.MyWorkSummary{WaitingForMe: 1}
	both := workitemmodel.MyWorkSummary{WaitingForMe: 1, WaitingForOthers: 1}
	openBranches(1)
	check(first, mine, mine, one)
	pending := submit("my-work-first")
	check(first, mine, workitemmodel.MyWorkPendingExecution, workitemmodel.MyWorkSummary{WaitingForMe: 1, PendingExecution: 1})
	check(second, "", mine, one)
	worker := nodecomplete.New(platformdb.NewTxManager(db), world.WorkItems)
	processed, err := worker.RunNextRecordNodeIntent(ctx)
	must(t, err)
	if !processed {
		t.Fatal("worker missed the submitted vote")
	}
	check(first, mine, others, both)
	check(second, "", mine, one)
	_, err = world.WorkItems.WithdrawRecordNodeIntent(ctx, actor, project.ID, pending.ID)
	must(t, err)
	check(first, mine, mine, one)
	submit("my-work-revoked")
	setRole(first, "viewer")
	check(first, "", "", workitemmodel.MyWorkSummary{})
	setRole(first, "editor")
	flow, err := world.WorkItems.RecordNodeSubmissionFlow(ctx, actor, project.ID, item.ID)
	must(t, err)
	if sub := requireNodeState(t, flow, "verify", "active").Submission; sub == nil || sub.State != "rejected" {
		t.Fatalf("expected a rejected vote after regrant: %+v", sub)
	}
	check(first, mine, mine, one)

	act(first, "verify", workitemmodel.RecordNodeActionInput{Attempt: 1, Action: "confirm"})
	check(first, mine, others, both)
	flow, err = world.WorkItems.RecordNodeSubmissionFlow(ctx, actor, project.ID, item.ID)
	must(t, err)
	if requireNodeState(t, flow, "verify", "active").CanSubmit || !requireNodeState(t, flow, "build", "active").CanSubmit {
		t.Fatal("detail and queue disagree about the caller's outstanding confirmations")
	}
	adminActor := workItemActorForAPITest(t, admin)
	frozen, err := world.WorkItems.FreezeRecord(ctx, adminActor, project.ID, item.ID, workitemmodel.FreezeRecordInput{
		Revision: currentWorkItemRevision(t, world, admin, project.ID, item.ID),
	})
	must(t, err)
	check(first, workitemmodel.MyWorkFrozen, workitemmodel.MyWorkFrozen, workitemmodel.MyWorkSummary{Frozen: 1})
	_, err = world.WorkItems.UnfreezeRecord(ctx, adminActor, project.ID, item.ID, workitemmodel.UnfreezeRecordInput{Revision: frozen.WorkItemRevision})
	must(t, err)
	check(first, mine, others, both)
	act(first, "build", workitemmodel.RecordNodeActionInput{Attempt: 1, Action: "confirm"})
	act(second, "verify", workitemmodel.RecordNodeActionInput{Attempt: 1, Action: "confirm", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"通过"`)}})
	act(admin, "ship", workitemmodel.RecordNodeActionInput{Attempt: 1, Action: "return", TargetNodeID: "intake", Reason: "再次检查"})
	openBranches(2)
	check(first, mine, mine, one)
}

type credentialTransport struct {
	base        http.RoundTripper
	host, token string
}

func (c credentialTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = c.host
	r.Header.Set("Authorization", c.token)
	return c.base.RoundTrip(r)
}

type toolClient struct {
	t       *testing.T
	session *mcp.ClientSession
}

// The official client negotiates the protocol, as the assistants of people do.
func connectTools(t *testing.T, server *httptest.Server, host, path, token string) toolClient {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: server.URL + path, DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: credentialTransport{server.Client().Transport, host, token}},
	}, nil)
	must(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return toolClient{t, session}
}

func (c toolClient) names() []string {
	c.t.Helper()
	list, err := c.session.ListTools(c.t.Context(), nil)
	must(c.t, err)
	names := make([]string, 0, len(list.Tools))
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// call returns the text of a refusal, or decodes the result.
func (c toolClient) call(name string, arguments, result any) string {
	c.t.Helper()
	got, err := c.session.CallTool(c.t.Context(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	must(c.t, err)
	text := got.Content[0].(*mcp.TextContent).Text
	if got.IsError {
		return text
	}
	if result != nil {
		must(c.t, json.Unmarshal([]byte(text), result))
	}
	return ""
}

func (c toolClient) refused(name string, arguments any, code string) {
	c.t.Helper()
	if text := c.call(name, arguments, nil); !strings.HasPrefix(text, code+": ") {
		c.t.Fatalf("%s: got %q, want the refusal %s", name, text, code)
	}
}

type toolRecord struct {
	ID, Title, Revision string
	Status              struct{ ID, Name, Category string }
	Fields              []struct {
		ID       string
		ReadOnly bool
		Value    json.RawMessage
		Options  []struct{ ID, Name string }
	}
	Comments []struct{ ID, AuthorMemberID, Body string }
}

func (r toolRecord) field(id string) (json.RawMessage, bool) {
	for _, field := range r.Fields {
		if field.ID == id {
			return field.Value, true
		}
	}
	return nil, false
}

const (
	runToolsPath    = "/open/v1/agent-runtime/v1/mcp"
	memberToolsPath = "/open/v1/mcp"
)

type toolRun struct {
	member  identitybiz.TenantMember
	item    workitemmodel.Record
	agents  *agent.Service
	command agentbiz.RuntimeCommand
	ref     agentbiz.AttemptRef
	token   string
}

// The editor assigns the item to an agent, which starts to work. The agent is
// also the reviewer of the item, so it sees a field that the editor does not.
func startToolRun(t *testing.T, world authzWorkItemWorld) toolRun {
	t.Helper()
	ctx, project := world.ctx, world.project.ID
	tools := []string{"record_read", "record_search", "comment_add", "record_patch", "ask_human"}
	member, runtime := provisionRunAgent(t, world, tools...)
	item := world.ticket("Shot list", "Only for reviewers", "1", false)
	item = authzWorldResult(world.workItems.UpdateRecord(ctx, workItemActorForAPITest(t, world.admin), project, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, RoleAssignments: map[string][]string{"review-lead": {member.ID}},
	})).require(t)
	item = authzWorldResult(world.workItems.UpdateRecord(ctx, workItemActorForAPITest(t, world.editor), project, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, AssigneeIDs: []string{member.ID},
	})).require(t)
	agents := agent.NewService(platformdb.NewTxManager(world.db))
	subject, epoch, err := agents.ResolveRuntimeToken(ctx, world.admin.TenantID, runtime.Token)
	must(t, err)
	cmd := agentbiz.RuntimeCommand{Subject: subject, KeyEpoch: epoch, InstanceID: uuid.NewString(), RequestID: "tools", IdempotencyKey: "register"}
	authzWorldResult(agents.Register(ctx, cmd, agentbiz.RegisterInput{ProtocolVersion: 1, Profiles: []string{"storyboard"}, Models: []string{"local"}, Tools: tools})).require(t)
	cmd.IdempotencyKey = uuid.NewString()
	claim := authzWorldResult(agents.Claim(ctx, cmd, agentbiz.ClaimInput{ClaimKey: cmd.IdempotencyKey})).require(t)
	if claim == nil {
		t.Fatal("the assignment did not start a run")
	}
	cmd.IdempotencyKey = uuid.NewString()
	execution := authzWorldResult(agents.Start(ctx, cmd, claim.AttemptRef, agentbiz.StartInput{ConfigDigest: claim.ConfigDigest})).require(t)
	if execution.Mode != "execute" || execution.TriggeredBy != world.editor.MemberID || execution.RecordID != item.ID {
		t.Fatalf("unexpected run %s of %s", execution.Mode, execution.TriggeredBy)
	}
	return toolRun{member, item, agents, cmd, claim.AttemptRef, execution.Token}
}

func TestAgentRunToolsOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	ctx, project := world.ctx, world.project.ID
	run := startToolRun(t, world)
	tls := httptest.NewTLSServer(world.http.server.Config.Handler)
	defer tls.Close()
	host := authzWorldResult(orgHostForFixture(ctx, world.identity, world.admin.TenantID)).require(t)
	world.http.expectProblem("POST", runToolsPath, "Bearer "+run.token, nil, 403, "https_required")
	tools := connectTools(t, tls, host, runToolsPath, "Bearer "+run.token)
	if names := tools.names(); !slices.Equal(names, []string{"ask_human", "comment_add", "record_patch", "record_read", "record_search"}) {
		t.Fatalf("tools of an assigned agent: %v", names)
	}

	hidden := world.ticket("Shot secret", "", "2", true)
	// An agent-only row between two shared rows must not consume a page slot.
	admin := workItemActorForAPITest(t, world.admin)
	authzWorldResult(world.workItems.UpdateRecord(ctx, admin, project, hidden.ID, workitemtx.UpdateRecordTxInput{
		Revision: hidden.Revision, RoleAssignments: map[string][]string{"review-lead": {run.member.ID}},
	})).require(t)
	open := world.ticket("Shot open", "", "3", false)
	type searchResult struct {
		Items      []struct{ ID, Title string }
		NextCursor string
	}
	var found searchResult
	if text := tools.call("record_search", map[string]any{"search": "Shot"}, &found); text != "" || len(found.Items) != 2 ||
		slices.ContainsFunc(found.Items, func(item struct{ ID, Title string }) bool { return item.ID == hidden.ID }) {
		t.Fatalf("search: %q %+v", text, found)
	}
	var first, second searchResult
	if text := tools.call("record_search", map[string]any{"search": "Shot", "limit": 1}, &first); text != "" ||
		len(first.Items) != 1 || first.Items[0].ID != open.ID || first.NextCursor == "" {
		t.Fatalf("first page: %q %+v", text, first)
	}
	if text := tools.call("record_search", map[string]any{"search": "Shot", "limit": 1, "cursor": first.NextCursor}, &second); text != "" ||
		len(second.Items) != 1 || second.Items[0].ID != run.item.ID || second.NextCursor != "" {
		t.Fatalf("second page: %q %+v", text, second)
	}
	tools.refused("record_search", map[string]any{"search": "Other", "cursor": first.NextCursor}, "invalid_cursor")
	tools.refused("record_read", map[string]any{"recordId": hidden.ID}, "record_not_found")

	read := func() toolRecord {
		t.Helper()
		var record toolRecord
		if text := tools.call("record_read", map[string]any{}, &record); text != "" {
			t.Fatal(text)
		}
		return record
	}
	record := read()
	// The agent alone could read the notes. The member it works for cannot.
	if _, leaked := record.field("notes-world"); leaked || record.ID != run.item.ID || record.Status.Name != "待处理" {
		t.Fatalf("record of the run: %+v", record)
	}
	if state, ok := record.field("state-world"); !ok || string(state) != `"done-world"` {
		t.Fatalf("state is %s", state)
	}

	var added, again struct{ CommentID string }
	for _, result := range []any{&added, &again} {
		if text := tools.call("comment_add", map[string]any{"body": "Three shots are missing."}, result); text != "" {
			t.Fatal(text)
		}
	}
	if added.CommentID == "" || added != again {
		t.Fatalf("a repeated comment: %+v %+v", added, again)
	}
	tools.refused("record_patch", map[string]any{"revision": record.Revision, "values": map[string]any{"notes-world": "changed"}}, "field_write_forbidden")
	tools.refused("record_patch", map[string]any{"revision": strings.Repeat("0", 64), "title": "Old"}, "stale_revision")
	var patched struct{ Revision string }
	if text := tools.call("record_patch", map[string]any{
		"revision": record.Revision, "title": "Shot list, checked", "values": map[string]any{"rank-world": 7},
	}, &patched); text != "" {
		t.Fatal(text)
	}
	tools.refused("record_patch", map[string]any{"revision": record.Revision, "title": "Again"}, "stale_revision")
	record = read()
	if rank, _ := record.field("rank-world"); record.Title != "Shot list, checked" || string(rank) != "7" || record.Revision != patched.Revision ||
		len(record.Comments) != 1 || record.Comments[0].AuthorMemberID != run.member.ID {
		t.Fatalf("after the changes: %+v", record)
	}
	activities := authzWorldResult(run.agents.Activities(ctx, identityTestSubject(t, world.editor), project, run.ref.RunID, 0, 0)).require(t)
	evidence := 0
	for _, activity := range activities.Items {
		if activity.Kind == "tool" && activity.Origin == "server" && activity.Summary != "" {
			evidence++
		}
	}
	if evidence != 2 {
		t.Fatalf("%d changes left evidence, want one comment and one update", evidence)
	}

	var asked struct {
		Status string
		Stop   bool
	}
	if text := tools.call("ask_human", map[string]any{"question": "Day or night?"}, &asked); text != "" || !asked.Stop || asked.Status != "waiting_input" {
		t.Fatalf("question: %q %+v", text, asked)
	}
	if _, err := tools.session.CallTool(ctx, &mcp.CallToolParams{Name: "record_read"}); err == nil {
		t.Fatal("the credential still works after the question")
	}
}

// Losing the access of either member stops a change, also when the credential
// was valid a moment before.
func TestAgentRunToolsFollowAccessOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	ctx, project := world.ctx, world.project.ID
	run := startToolRun(t, world)
	actor := workItemActorForAPITest(t, world.admin)
	title := "Changed by an agent"
	scope := authzWorldResult(run.agents.ResolveRunToken(ctx, world.admin.TenantID, run.token)).require(t)
	credential := workitembiz.AgentRun{Subject: scope.Subject, Token: run.token, RequestID: "direct"}
	if !scope.Allows(agentbiz.ToolPatchRecord) || scope.Allows(agentbiz.ToolTransition) || scope.RecordID != run.item.ID {
		t.Fatalf("scope of the run: %+v", scope)
	}
	mismatched := credential
	mismatched.Subject = actor.Subject
	_, err := world.workItems.CommentAsAgent(ctx, mismatched, "Wrong subject", "wrong-subject")
	requireDomainError(t, err, http.StatusForbidden, "agent_tool_forbidden")
	scope.Mode = "consult"
	if scope.Allows(agentbiz.ToolPatchRecord) || !scope.Allows(agentbiz.ToolAddComment) {
		t.Fatal("an answer to a mention must not change the item")
	}
	authzWorldResult(world.definitions.SetProjectMember(ctx, world.adminActor, project, world.editor.MemberID, "viewer")).require(t)
	current := authzWorldResult(world.workItems.Record(ctx, actor, project, run.item.ID)).require(t)
	if _, err := world.workItems.UpdateAsAgent(ctx, credential, workitembiz.AgentUpdateInput{Title: &title, Revision: current.WorkItemRevision}); err == nil {
		t.Fatal("the agent changed an item that its member can only read")
	}
	if _, err := world.workItems.CommentAsAgent(ctx, credential, "Still here?", "one"); err == nil {
		t.Fatal("the agent commented for a member who can only read")
	}
	after := authzWorldResult(world.workItems.Record(ctx, actor, project, run.item.ID)).require(t)
	comments := authzWorldResult(world.workItems.RecordComments(ctx, actor, project, run.item.ID, workitembiz.RecordPageQuery{})).require(t)
	if after.Title != "Shot list" || len(comments.Items) != 0 {
		t.Fatalf("refused commands left changes: %q, %d comments", after.Title, len(comments.Items))
	}
	ended := authzWorldResult(run.agents.Run(ctx, identityTestSubject(t, world.admin), project, run.ref.RunID)).require(t)
	if ended.Status != "cancelled" || ended.Reason != "access_revoked" {
		t.Fatalf("the run is %s (%s)", ended.Status, ended.Reason)
	}
}

func TestMemberToolsOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	ctx, project := world.ctx, world.project.ID
	item := world.ticket("Plan the shoot", "Only for reviewers", "1", false)
	host := authzWorldResult(orgHostForFixture(ctx, world.identity, world.admin.TenantID)).require(t)
	connect := func(token string) toolClient { return connectTools(t, world.http.server, host, memberToolsPath, token) }
	editor := connect(world.reader)
	if names := editor.names(); !slices.Equal(names, []string{"comment_add", "my_work", "record_patch", "record_read", "record_search"}) {
		t.Fatalf("tools of a member: %v", names)
	}
	target := map[string]any{"projectId": project, "recordId": item.ID}
	with := func(extra map[string]any) map[string]any {
		arguments := map[string]any{}
		for _, part := range []map[string]any{target, extra} {
			for key, value := range part {
				arguments[key] = value
			}
		}
		return arguments
	}
	var record toolRecord
	if text := editor.call("record_read", target, &record); text != "" {
		t.Fatal(text)
	}
	if _, leaked := record.field("notes-world"); leaked {
		t.Fatal("a member read a field of reviewers")
	}
	if text := editor.call("record_patch", with(map[string]any{"revision": record.Revision, "values": map[string]any{"rank-world": 4}}), nil); text != "" {
		t.Fatal(text)
	}
	if text := editor.call("comment_add", with(map[string]any{"body": "Done."}), nil); text != "" {
		t.Fatal(text)
	}
	viewer := connect(world.readOnly)
	viewer.refused("comment_add", with(map[string]any{"body": "Me too."}), "project_read_only")
	viewer.refused("record_read", map[string]any{"projectId": project, "recordId": "nope"}, "invalid_record")
	if text := viewer.call("record_search", map[string]any{"projectId": project, "limit": 51}, nil); !strings.HasPrefix(text, "invalid_limit: ") {
		t.Fatalf("limit: %q", text)
	}
	var waiting struct{ Items []struct{ ID string } }
	if text := editor.call("my_work", map[string]any{}, &waiting); text != "" || len(waiting.Items) != 0 {
		t.Fatalf("my work: %q %+v", text, waiting)
	}

	// A token of an agent member stays read-only. Only a run can write for it.
	member, _ := provisionRunAgent(t, world)
	legacy := authzWorldResult(world.identity.IssueMemberAccessToken(ctx, identityTestSubject(t, world.admin), member.ID, identitybiz.IssueMemberAccessTokenInput{Name: "Agent"})).require(t)
	world.http.expectProblem("POST", memberToolsPath, "Bearer "+legacy.Token, nil, 403, "agent_token_read_only")
	world.http.expectProblem("POST", memberToolsPath, "", nil, 401, "unauthenticated")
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

		// Required fields apply only when creating a work item.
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

		uploaded := uploadAPITestAttachment(t, db, store, world, admin, project.ID, "spec.txt", []byte("preset-file"))
		_, err = world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, admin), project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "含附件", Values: map[string]json.RawMessage{"docs": attachmentFieldValue(t, uploaded.ID)},
		})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_preset")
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

		// Copy only values the caller can read and reuse.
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

		hiddenSource, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "secret_type", Title: "保密工作项",
		}, "")
		must(t, err)
		_, err = world.WorkItems.CreateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, workitemmodel.CreateRecordPresetInput{
			SourceRecordID: hiddenSource.ID, Name: "不可见来源",
		})
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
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
		hiddenTitle := "不可见"
		_, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, secretPreset.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: secretPreset.Revision, Title: &hiddenTitle,
		})
		requireDomainError(t, err, http.StatusNotFound, "record_preset_not_found")
		err = world.WorkItems.DeleteRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, secretPreset.ID, secretPreset.Revision)
		requireDomainError(t, err, http.StatusNotFound, "record_preset_not_found")
		_, err = createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "bug", PresetID: secretPreset.ID, Title: "不可见的其他类型",
		}, "")
		requireDomainError(t, err, http.StatusBadRequest, "record_preset_not_found")
		adminList, err := world.WorkItemProjects.ListRecordPresets(ctx, workItemActorForAPITest(t, admin), project.ID, workitemquery.RecordPresetListQuery{})
		must(t, err)
		if len(adminList.Items) != 5 {
			t.Fatalf("admin should see all 5 presets, got %d", len(adminList.Items))
		}

		// Cursor tokens need stable tie breaks even for long Unicode names.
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

		// A failed outbox write must roll back both the edit and the audit row.
		newName := "Delta Bug Renamed"
		_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_preset_update
			CHECK (event_type <> 'project.record_preset_updated') NOT VALID`)
		must(t, err)
		_, updateErr := world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, bugPreset.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: bugPreset.Revision, Name: &newName,
		})
		_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_preset_update`)
		must(t, err)
		if updateErr == nil {
			t.Fatal("preset edit committed despite rejected outbox event")
		}
		original, err := world.WorkItemProjects.GetRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, bugPreset.ID)
		must(t, err)
		if original.Name != bugPreset.Name || original.Revision != bugPreset.Revision {
			t.Fatalf("rejected edit changed preset: %+v", original)
		}
		bugPreset, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, bugPreset.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: bugPreset.Revision, Name: &newName,
		})
		must(t, err)
		unchanged, err := world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, bugPreset.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: bugPreset.Revision, Name: &newName, Values: map[string]json.RawMessage{},
		})
		must(t, err)
		if unchanged.Revision != bugPreset.Revision || !unchanged.UpdatedAt.Equal(bugPreset.UpdatedAt) {
			t.Fatalf("identical edit advanced the preset: %+v", unchanged)
		}
		must(t, world.WorkItems.DeleteRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, bugPreset.ID, bugPreset.Revision))
		var createdAudit, updatedAudit, deletedAudit, customerVisible int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM audit_events WHERE (tenant_id, project_id, resource_type, resource_id, event_type) = ($1, $2, 'record_preset', $3, 'project.record_preset_created')),
			(SELECT count(*) FROM audit_events WHERE (tenant_id, project_id, resource_type, resource_id, event_type) = ($1, $2, 'record_preset', $3, 'project.record_preset_updated')),
			(SELECT count(*) FROM audit_events WHERE (tenant_id, project_id, resource_type, resource_id, event_type) = ($1, $2, 'record_preset', $3, 'project.record_preset_deleted')),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id) = ($1, $2) AND event_type LIKE 'project.record_preset_%' AND (customer_visible OR customer_payload IS NOT NULL))`,
			admin.TenantID, project.ID, bugPreset.ID).Scan(&createdAudit, &updatedAudit, &deletedAudit, &customerVisible))
		if createdAudit != 1 || updatedAudit != 1 || deletedAudit != 1 || customerVisible != 0 {
			t.Fatalf("unexpected preset audit/outbox counts: created=%d updated=%d deleted=%d customerVisible=%d",
				createdAudit, updatedAudit, deletedAudit, customerVisible)
		}

		// Removing a type must not leave presets for its future namesake.
		def.Types = def.Types[:3]
		_, err = publishAPITestDefinition(ctx, world.Definition, defAdmin, project.ID, def)
		must(t, err)
		var remainingTemp int
		must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_presets WHERE (tenant_id, project_id, id) = ($1, $2, $3::uuid)`,
			admin.TenantID, project.ID, tempPreset.ID).Scan(&remainingTemp))
		if remainingTemp != 0 {
			t.Fatalf("expected publication to remove temp_type preset, still found %d", remainingTemp)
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
					// Write access alone cannot authorize a copy.
					{FieldID: "write_open_hidden", ReadGroupIDs: []string{adminGroup.ID}},
				},
			}},
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "预设隐藏字段项目", SpaceID: space.ID}, def)
		must(t, err)
		_, err = world.Definition.SetProjectMember(ctx, defAdmin, project.ID, lin.MemberID, "editor")
		must(t, err)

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

		gotLin, err := world.WorkItemProjects.GetRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, preset.ID)
		must(t, err)
		if _, leaked := gotLin.Values["secret_field"]; leaked {
			t.Fatalf("hidden field leaked on get: %+v", gotLin.Values)
		}
		if _, leaked := gotLin.Values["write_open_hidden"]; leaked || compactJSON(t, gotLin.Values["public_note"]) != `"v1"` {
			t.Fatalf("read-restricted field leaked on get: %+v", gotLin.Values)
		}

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

		linActor := workItemActorForAPITest(t, lin)
		createInput := workitemmodel.CreateWorkItemInput{TypeID: "story", PresetID: preset.ID}
		createdByLin, err := world.WorkItems.CreateWorkItem(ctx, linActor, project.ID, createInput, "replay-preset")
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

		// A receipt outlives its preset but cannot restore revoked read access.
		must(t, world.WorkItems.DeleteRecordPreset(ctx, linActor, project.ID, preset.ID, updatedLin.Revision))
		def.Types[0].FieldBindings[0].ReadGroupIDs = []string{adminGroup.ID}
		def.Types[0].FieldBindings[1].WriteGroupIDs = []string{adminGroup.ID}
		_, err = publishAPITestDefinition(ctx, world.Definition, defAdmin, project.ID, def)
		must(t, err)
		replayed, err := world.WorkItems.CreateWorkItem(ctx, linActor, project.ID, createInput, "replay-preset")
		must(t, err)
		if replayed.ID != createdByLin.ID || len(replayed.Values) != 0 {
			t.Fatalf("replay changed the record or disclosed a revoked field: %+v", replayed)
		}
		_, err = world.WorkItems.CreateWorkItem(ctx, linActor, project.ID, createInput, "new-key")
		requireDomainError(t, err, http.StatusBadRequest, "record_preset_not_found")

		// Omitting a readable value in a replacement still requires permission to clear it.
		restricted, err := world.WorkItems.CreateRecordPreset(ctx, linActor, project.ID, workitemmodel.CreateRecordPresetInput{
			TypeID: "story", Name: "只读值",
		})
		must(t, err)
		restricted, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, admin), project.ID, restricted.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: restricted.Revision, Values: map[string]json.RawMessage{"extra_note": json.RawMessage(`"只读"`)},
		})
		must(t, err)
		_, err = world.WorkItems.UpdateRecordPreset(ctx, linActor, project.ID, restricted.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: restricted.Revision, Values: map[string]json.RawMessage{},
		})
		requireDomainError(t, err, http.StatusForbidden, "field_write_forbidden")
		kept, err := world.WorkItemProjects.GetRecordPreset(ctx, linActor, project.ID, restricted.ID)
		must(t, err)
		if kept.Revision != restricted.Revision || compactJSON(t, kept.Values["extra_note"]) != `"只读"` {
			t.Fatalf("failed replacement changed the restricted field: %+v", kept)
		}
		title := "保留只读值"
		updated, err := world.WorkItems.UpdateRecordPreset(ctx, linActor, project.ID, restricted.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: kept.Revision, Title: &title, Values: kept.Values,
		})
		must(t, err)
		if updated.Title != title || updated.Revision != kept.Revision+1 || compactJSON(t, updated.Values["extra_note"]) != `"只读"` {
			t.Fatalf("read-only field failed to round-trip: %+v", updated)
		}
	})

	t.Run("JSONB expansion rolls back oversized presets", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "预设数值空间")
		must(t, err)
		def := configmodel.ProjectDefinition{Types: []configmodel.ProjectWorkItemType{{ID: "story", Key: "story", Name: "需求"}}}
		values := make(map[string]json.RawMessage)
		for i := range 17 {
			id := fmt.Sprintf("amount_%d", i)
			def.Fields = append(def.Fields, configmodel.ProjectField{ID: id, Key: id, Name: fmt.Sprintf("数值%d", i), Kind: "number"})
			def.Types[0].FieldBindings = append(def.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: id})
			values[id] = json.RawMessage("1e-16000")
		}
		project, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "预设数值项目", SpaceID: space.ID}, def)
		must(t, err)
		actor := workItemActorForAPITest(t, admin)
		_, err = world.WorkItems.CreateRecordPreset(ctx, actor, project.ID, workitemmodel.CreateRecordPresetInput{
			Name: "超限", TypeID: "story", Values: values,
		})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_fields")
		page, err := world.WorkItemProjects.ListRecordPresets(ctx, actor, project.ID, workitemquery.RecordPresetListQuery{})
		must(t, err)
		if len(page.Items) != 0 {
			t.Fatalf("oversized preset committed: %+v", page)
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

		scopes := []string{"events:read", "work_items:read", "work_items:write"}
		credential := installAutomationApp(t, world, admin, project, "预设禁止应用", "editor", scopes)
		app := issueReviewSubscriber(t, world.OpenPlatform, credential, scopes)
		appActor := workItemActorForAPITest(t, app)
		_, err = world.WorkItemProjects.ListRecordPresets(ctx, appActor, project.ID, workitemquery.RecordPresetListQuery{})
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
		_, err = world.WorkItemProjects.GetRecordPreset(ctx, appActor, project.ID, first.ID)
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
		_, err = world.WorkItems.CreateRecordPreset(ctx, appActor, project.ID, workitemmodel.CreateRecordPresetInput{TypeID: "story", Name: "应用预设"})
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
		_, err = world.WorkItems.UpdateRecordPreset(ctx, appActor, project.ID, first.ID, workitemmodel.UpdateRecordPresetInput{Revision: first.Revision, Name: &renameByZhou})
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
		err = world.WorkItems.DeleteRecordPreset(ctx, appActor, project.ID, first.ID, first.Revision)
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
		_, err = createAPITestRecord(t, world.WorkItems, ctx, app, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "story", Title: "应用使用预设", PresetID: first.ID,
		}, "")
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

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

		// Ownership cannot restore a revoked creation right.
		def.Types[0].ActionPolicy = def.Types[2].ActionPolicy
		_, err = publishAPITestDefinition(ctx, world.Definition, defAdmin, project.ID, def)
		must(t, err)
		_, err = world.WorkItems.UpdateRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, first.ID, workitemmodel.UpdateRecordPresetInput{
			Revision: updated.Revision, Name: &staleName,
		})
		requireDomainError(t, err, http.StatusForbidden, actionPolicyDenied)
		err = world.WorkItems.DeleteRecordPreset(ctx, workItemActorForAPITest(t, lin), project.ID, first.ID, updated.Revision)
		requireDomainError(t, err, http.StatusForbidden, actionPolicyDenied)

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

		_, err = createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:   "story",
			Title:    "   ",
			PresetID: preset.ID,
			Values:   map[string]json.RawMessage{"req_summary": json.RawMessage(`"ok"`)},
		}, "")
		requireDomainError(t, err, http.StatusBadRequest, "invalid_title")

		_, err = createAPITestRecord(t, world.WorkItems, ctx, lin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID:   "story",
			PresetID: preset.ID,
		}, "")
		requireFieldError(t, err, "required_field", "req_summary")

		// Explicit null suppresses preset values and type defaults.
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

		// An older preset may contain values the new schema cannot accept.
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

		// A later edit must leave the original record and receipt intact.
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
		// The original preset ID is part of the request fingerprint.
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

	t.Run("member routes and cross-project and cross-tenant isolation", func(t *testing.T) {
		space, err := world.Definition.CreateSpace(ctx, defAdmin, "预设隔离空间")
		must(t, err)
		def := configmodel.ProjectDefinition{
			Types: []configmodel.ProjectWorkItemType{{ID: "story", Key: "story", Name: "需求"}},
		}
		projectA, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "预设项目A", SpaceID: space.ID}, def)
		must(t, err)
		projectB, err := createDefinedProject(ctx, world.Definition, defAdmin, configmodel.CreateProjectInput{Name: "预设项目B", SpaceID: space.ID}, def)
		must(t, err)

		handler := memberTestHandler(t, world, admin, api.Config{})
		request := func(method, path, body string, status int) []byte {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			if body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != status {
				t.Fatalf("%s %s returned HTTP %d: %s", method, path, rec.Code, rec.Body)
			}
			return rec.Body.Bytes()
		}
		base := "/open/v1/projects/" + projectA.ID
		list := base + "/record-presets"
		for _, invalid := range []string{
			`{"typeId":"story","name":"重复","name":"属性"}`,
			`{"typeId":"story","name":"未知属性","revision":1}`,
			`{"typeId":"story","name":"空值","values":null}`,
		} {
			request(http.MethodPost, list, invalid, http.StatusBadRequest)
		}
		var presetA workitemmodel.RecordPreset
		body := request(http.MethodPost, list, `{"typeId":"story","name":"项目预设","title":"预设标题"}`, http.StatusCreated)
		must(t, json.Unmarshal(body, &presetA))
		if !workitemmodel.ValidWorkItemID(presetA.ID) || presetA.Revision != 1 || presetA.Values == nil {
			t.Fatalf("bad preset response: %s", body)
		}
		item := list + "/" + presetA.ID
		page := request(http.MethodGet, list+"?typeId=story", "", http.StatusOK)
		if !bytes.Contains(page, []byte(presetA.ID)) || bytes.Contains(page, []byte(`"values"`)) {
			t.Fatalf("bad preset summary: %s", page)
		}
		request(http.MethodPatch, item, `{"revision":1,"title":"更新后的标题","values":{}}`, http.StatusOK)
		must(t, json.Unmarshal(request(http.MethodGet, item, "", http.StatusOK), &presetA))
		if presetA.Revision != 2 || presetA.Title != "更新后的标题" {
			t.Fatalf("preset edit missing from detail: %+v", presetA)
		}
		var record workitemmodel.WorkItemSnapshot
		must(t, json.Unmarshal(request(http.MethodPost, base+"/records", `{"typeId":"story","presetId":"`+presetA.ID+`"}`, http.StatusCreated), &record))
		if record.Title != presetA.Title {
			t.Fatalf("record did not inherit preset title: %+v", record)
		}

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

		otherAdmin := otherTenantAdmin(t, db)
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

		if body := request(http.MethodDelete, item+"?revision=2", "", http.StatusNoContent); len(body) != 0 {
			t.Fatalf("delete returned a body: %s", body)
		}
		request(http.MethodGet, item, "", http.StatusNotFound)
	})
}

func TestRecordImportDiscardsStagedEventWithFailedRowOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "导入事件保存点")
	must(t, err)
	release, err := projectfixture.PublishTemplate(ctx, world.Definition, definitionActorForAPITest(t, admin), space.ID, projectfixture.SampleDefinition())
	must(t, err)
	project, err := world.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{
		Name: "导入事件保存点", SpaceID: space.ID, TemplateID: release.ID, TemplateRevision: release.Revision,
	})
	must(t, err)

	const rejectedTitle = "已暂存事件后拒绝"
	var rejectedEventID string
	var rejectedOutboxPosition int64
	hooks := world.CrossSpace.Hooks()
	original := hooks.OnProjectEvent
	hooks.OnProjectEvent = func(ctx context.Context, tx *sql.Tx, event crossspacemodel.Event, snapshot json.RawMessage, changes []crossspacemodel.EventFieldChange) error {
		if err := original(ctx, tx, event, snapshot, changes); err != nil {
			return err
		}
		if event.Type != "work_item.created" {
			return nil
		}
		var title string
		if err := tx.QueryRowContext(ctx, `SELECT title FROM records WHERE (tenant_id, project_id, id) = ($1,$2,$3)`,
			event.TenantID, event.ProjectID, event.Resource.ID).Scan(&title); err != nil {
			return err
		}
		if title != rejectedTitle {
			return nil
		}
		if err := tx.QueryRowContext(ctx, `SELECT position FROM event_outbox WHERE event_id = $1`,
			event.EventID).Scan(&rejectedOutboxPosition); err != nil {
			return err
		}
		rejectedEventID = event.EventID
		return errs.Conflict("test_import_row_rejected", "测试在工作项事件暂存后拒绝导入行")
	}
	manager := platformdb.NewTxManager(db)
	importer := datafixture.NewImportExportService(manager, datafixture.NewWorkItemService(manager, hooks), hooks)
	actor := importexportbiz.Actor{Subject: identityTestSubject(t, admin), RequestID: admin.RequestID}
	session, err := importer.CreateRecordImport(ctx, actor, project.ID, importexportbiz.CreateRecordImportInput{
		TypeID: "bug", FileName: "items.csv",
		Content: strings.NewReader("__title\n正常第一行\n" + rejectedTitle + "\n正常第三行\n"),
	})
	must(t, err)
	preview, err := importer.PreviewRecordImport(ctx, actor, project.ID, session.ID)
	must(t, err)
	if preview.CreatableRows != 3 {
		t.Fatalf("expected three creatable rows at preview, got %+v", preview)
	}
	_, err = importer.ApplyRecordImport(ctx, actor, project.ID, session.ID, importexportbiz.ApplyRecordImportInput{
		PreviewHash: preview.PreviewHash, IdempotencyKey: "apply-event-savepoint",
	})
	must(t, err)
	var before int64
	must(t, db.QueryRowContext(ctx, `SELECT COALESCE(max(last_sequence), 0) FROM event_log_streams
		WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2)`, admin.TenantID, project.ID).Scan(&before))
	for range 5 {
		worked, err := importer.RunNextRecordImport(ctx)
		must(t, err)
		if !worked {
			break
		}
	}
	done, err := importer.RecordImport(ctx, actor, project.ID, session.ID)
	must(t, err)
	if done.CreatedRows != 2 || done.FailedRows != 1 || rejectedEventID == "" || rejectedOutboxPosition <= 0 {
		t.Fatalf("expected two commits and one failure after staging, got %+v, staged=%s/%d", done, rejectedEventID, rejectedOutboxPosition)
	}

	var clean, contiguous bool
	var created, completed int
	must(t, db.QueryRowContext(ctx, `SELECT
		NOT EXISTS (SELECT 1 FROM event_outbox WHERE event_id = $4 OR position = $5)
			AND NOT EXISTS (SELECT 1 FROM audit_events WHERE id = $4)
			AND NOT EXISTS (SELECT 1 FROM event_log_positions WHERE scope_kind = 'project' AND event_id = $4),
		min(stream_sequence) = $3 + 1 AND max(stream_sequence) = $3 + count(*),
		count(*) FILTER (WHERE event_type = 'work_item.created'),
		count(*) FILTER (WHERE event_type = 'work_item.import_completed')
		FROM event_log_positions
		WHERE (tenant_id, scope_kind, scope_id) = ($1, 'project', $2) AND stream_sequence > $3`,
		admin.TenantID, project.ID, before, rejectedEventID, rejectedOutboxPosition).Scan(&clean, &contiguous, &created, &completed))
	if !clean || !contiguous || created != 2 || completed != 1 {
		t.Fatalf("unexpected import event log outcome: rollback=%t contiguous=%t created=%d completed=%d", clean, contiguous, created, completed)
	}
}
