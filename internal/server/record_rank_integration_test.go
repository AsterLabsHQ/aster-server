package server_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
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
