package server_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordLinkViewAnchorGuardOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "按详情表单关联工作项")
	must(t, err)
	const viewID, sourceID, relationID = "dependencies", "primary", "followup"
	const defaultForm, reviewForm = "request-detail", "review-detail"
	form := func(id string, filter *viewsmodel.RecordQueryFilter) configmodel.ProjectForm {
		return configmodel.ProjectForm{ID: id, Key: id, Name: id, Context: "detail", TypeID: "request",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "links", Name: "关联",
				RelatedViews: []configmodel.ProjectDetailRelatedView{{ID: viewID, Name: "待跟踪",
					Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "缺陷", RelationID: relationID, Direction: "outbound", Filter: filter}},
					Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
				}},
			}}},
		}
	}
	config := configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: defaultForm, RoleIDs: []string{"qa"},
				DetailFormVariants: []configmodel.ProjectDetailFormVariant{{FormID: reviewForm, RoleIDs: []string{"qa"}}}},
			{ID: "issue", Key: "issue", Name: "缺陷", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "severity"}}},
		},
		Roles:     []configmodel.ProjectRoleDefinition{{ID: "qa", Key: "qa", Name: "评审"}},
		Fields:    []configmodel.ProjectField{{ID: "severity", Key: "severity", Name: "严重度", Kind: "text"}},
		Relations: []configmodel.Relation{{ID: relationID, Name: "缺陷跟踪", ReverseName: "涉及需求", SourceTypeID: "request", TargetTypeID: "issue"}},
		Forms: []configmodel.ProjectForm{
			form(defaultForm, &viewsmodel.RecordQueryFilter{FieldID: "severity", Operator: "is_set"}),
			form(reviewForm, &viewsmodel.RecordQueryFilter{FieldID: "severity", Operator: "eq", Value: json.RawMessage(`"critical"`)}),
		},
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "详情表单防过期", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	anchor, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "request", Title: "需求"}, "")
	must(t, err)
	severity := map[string]json.RawMessage{"severity": json.RawMessage(`"critical"`)}
	for _, title := range []string{"缺陷甲", "缺陷乙"} {
		_, err := createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: title, Values: severity}, "")
		must(t, err)
	}
	query := workitemfixture.RecordLinkCandidateQuery{ViewID: viewID, SourceID: sourceID, Limit: 1}
	load := func() workitemfixture.RecordLinkCandidatePage {
		t.Helper()
		result, err := repo.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, query)
		must(t, err)
		if len(result.Items) != 1 || result.NextCursor == "" {
			t.Fatalf("expected one candidate and a cursor: %+v", result)
		}
		return result
	}
	first := load()
	if first.FormID != defaultForm || !first.AnchorRevision.Valid() {
		t.Fatalf("candidate page lacked the anchor form and revision: %+v", first)
	}
	command := func(page workitemfixture.RecordLinkCandidatePage) workitemfixture.CreateRecordLinkFromViewInput {
		return workitemfixture.CreateRecordLinkFromViewInput{ViewID: viewID, SourceID: sourceID, RecordID: page.Items[0].ID,
			ExpectedConfigRevision: page.ConfigRevision, ExpectedFormID: page.FormID, ExpectedAnchorRevision: page.AnchorRevision}
	}
	staleAttach := func(input workitemfixture.CreateRecordLinkFromViewInput) {
		t.Helper()
		_, err := repo.WorkItems.CreateRecordLinkFromView(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, input)
		requireDomainError(t, err, http.StatusConflict, "stale_record_link_view")
	}
	staleCursor := func(cursor string) {
		t.Helper()
		next := query
		next.Cursor = cursor
		_, err := repo.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, next)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	}
	title := "改名后的需求"
	anchor, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, anchor.ID, workitemtx.UpdateRecordTxInput{Revision: anchor.Revision, Title: &title})
	must(t, err)
	staleAttach(command(first))
	staleCursor(first.NextCursor)
	renamed := load()
	if renamed.FormID != first.FormID || renamed.AnchorRevision == first.AnchorRevision || renamed.ConfigRevision != first.ConfigRevision {
		t.Fatalf("isolated anchor revision scenario changed its form or config: %+v", renamed)
	}
	anchor, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, anchor.ID, workitemtx.UpdateRecordTxInput{
		Revision: anchor.Revision, RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	})
	must(t, err)
	current := load()
	if current.FormID != reviewForm || current.ConfigRevision != renamed.ConfigRevision || current.AnchorRevision == renamed.AnchorRevision {
		t.Fatalf("role switch did not select the new form under the same configuration: %+v", current)
	}
	staleCursor(renamed.NextCursor)
	wrongForm := command(current)
	wrongForm.ExpectedFormID = defaultForm
	staleAttach(wrongForm)

	createInput := workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "从详情表单创建", Values: severity, ExpectedConfigRevision: &current.ConfigRevision,
		InitialLinks: []workitemmodel.CreateRecordInitialLink{{RelationID: relationID, Direction: "reverse", RecordID: anchor.ID,
			ViewID: viewID, SourceID: sourceID, ExpectedFormID: defaultForm, ExpectedAnchorRevision: current.AnchorRevision}},
	}
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, createInput, "stale-form")
	requireDomainError(t, err, http.StatusConflict, "stale_record_link_view")
	createInput.InitialLinks[0].ExpectedFormID = reviewForm
	createInput.InitialLinks[0].ExpectedAnchorRevision = renamed.AnchorRevision
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, createInput, "stale-anchor")
	requireDomainError(t, err, http.StatusConflict, "stale_record_link_view")
	var created, links, events int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM records WHERE (tenant_id, project_id, title) = ($1, $2, $3)),
		(SELECT count(*) FROM record_links WHERE (tenant_id, project_id, relation_id) = ($1, $2, $4)),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id) = ($1, $2) AND event_type = 'work_item.linked')`,
		admin.TenantID, project.ID, createInput.Title, relationID).Scan(&created, &links, &events))
	if created != 0 || links != 0 || events != 0 {
		t.Fatalf("stale commands wrote new records, links or events: %d, %d, %d", created, links, events)
	}

	_, err = repo.WorkItems.CreateRecordLinkFromView(ctx, workItemActorForAPITest(t, editor), project.ID, anchor.ID, command(current))
	must(t, err)
	createInput.InitialLinks[0].ExpectedAnchorRevision = current.AnchorRevision
	_, err = createAPITestRecord(t, repo.WorkItems, ctx, editor, project.ID, createInput, "current-view")
	must(t, err)
}
