package api_test

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"ones.local/backend/internal/contracts/workitemcontract"
	domain "ones.local/backend/internal/domain/openplatform"
	domainplanning "ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/kernel/configmodel"
)

func TestRecordPlanDraftApplicationScopesHTTPOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	h := world.http
	definition := workItemDeliveryDefinition("draft-scopes", "排期工作项", "填写排期状态")
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "draft-scope-task", Key: "draft-scope-task", Name: "可读排期任务", IsTask: true,
	})
	project := authzWorldResult(createDefinedProject(world.ctx, world.definitions, world.adminActor, configmodel.CreateProjectInput{
		Name: "计划草稿 scope 检查", SpaceID: world.project.SpaceID,
	}, definition)).require(t)
	root := authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, project.ID, workitemcontract.CreateWorkItemInput{
		TypeID: "ticket-draft-scopes", Title: "共享排期",
		Values: map[string]json.RawMessage{"state-draft-scopes": json.RawMessage(`"done-draft-scopes"`)},
	}, "")).require(t)
	task := authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, project.ID, workitemcontract.CreateWorkItemInput{
		TypeID: "draft-scope-task", Title: "可读计划行", OwnerID: root.ID,
	}, "")).require(t)

	approvedScopes := []string{domain.ApplicationScopeWorkItemsRead, domain.ApplicationScopeWorkItemsWrite}
	app := configurationHTTPDecode[domain.Application](h, http.MethodPost, "/open/v1/applications", world.owner,
		domain.CreateApplicationInput{Name: "计划草稿授权矩阵", Visibility: "private", Scopes: approvedScopes}, http.StatusCreated)
	installation := configurationHTTPDecode[domain.ApplicationInstallationCredential](h, http.MethodPost, "/open/v1/application-installations", world.owner,
		domain.InstallApplicationInput{ApplicationID: app.ID, Scopes: approvedScopes}, http.StatusCreated)
	grantPath := "/open/v1/application-installations/" + installation.Installation.ID + "/projects/" + project.ID
	h.request(http.MethodPut, grantPath, world.owner, map[string]string{"role": "editor"}, http.StatusOK)
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte(installation.ClientID+":"+installation.ClientSecret))
	issueToken := func(scopes ...string) string {
		t.Helper()
		requested := strings.Join(scopes, " ")
		token := configurationHTTPDecode[domain.ApplicationAccessToken](h, http.MethodPost, "/oauth/token", basic,
			url.Values{"grant_type": {"client_credentials"}, "scope": {requested}}, http.StatusOK)
		if token.AccessToken == "" || len(strings.Fields(token.Scope)) != len(scopes) {
			t.Fatal("OAuth token did not retain the requested scope subset")
		}
		for _, scope := range scopes {
			if !strings.Contains(" "+token.Scope+" ", " "+scope+" ") {
				t.Fatalf("issued token omitted %s", scope)
			}
		}
		return "Bearer " + token.AccessToken
	}
	readOnly := issueToken(domain.ApplicationScopeWorkItemsRead)
	writeOnly := issueToken(domain.ApplicationScopeWorkItemsWrite)
	readWrite := issueToken(approvedScopes...)

	planPath := "/open/v1/projects/" + project.ID + "/records/" + root.ID + "/plan"
	draftPath := planPath + "/draft"
	missingDraftPath := "/open/v1/projects/" + project.ID + "/records/019d2711-2d00-7000-8000-0000000000ff/plan/draft"
	const firstDay, secondDay = "2027-01-12", "2027-01-15"
	changes := func(day string) []domainplanning.RecordPlanDraftEdit {
		return []domainplanning.RecordPlanDraftEdit{{
			RowID: "record:" + task.ID,
			Dates: &domainplanning.RecordPlanDraftDates{StartDate: day, DueDate: day},
		}}
	}
	readDraft := func(auth string) domainplanning.RecordPlanDraft {
		t.Helper()
		return configurationHTTPDecode[domainplanning.RecordPlanDraft](h, http.MethodGet, draftPath, auth, nil, http.StatusOK)
	}
	saveDraft := func(revision domainplanning.RecordPlanDraftRevision, day string) domainplanning.RecordPlanDraft {
		t.Helper()
		return configurationHTTPDecode[domainplanning.RecordPlanDraft](h, http.MethodPatch, draftPath, readWrite,
			domainplanning.SaveRecordPlanDraftInput{Revision: revision, Changes: changes(day)}, http.StatusOK)
	}
	placeholderHash := strings.Repeat("0", 64)
	assertDeniedMutations := func(h configurationHTTP, path, auth string, revision domainplanning.RecordPlanDraftRevision) {
		h.t.Helper()
		h.expectProblem(http.MethodPatch, path, auth,
			domainplanning.SaveRecordPlanDraftInput{Revision: revision, Changes: changes(firstDay)}, http.StatusForbidden, "insufficient_scope")
		h.expectProblem(http.MethodPost, path+":reset", auth,
			domainplanning.ResetRecordPlanDraftInput{Revision: revision}, http.StatusForbidden, "insufficient_scope")
		h.expectProblem(http.MethodPost, path+":publish", auth,
			domainplanning.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: domainplanning.PreviewRecordPlanDraftInput{Revision: revision},
				PreviewHash: placeholderHash}, http.StatusForbidden, "insufficient_scope")
	}
	assertScopeDenials := func(h configurationHTTP, current, mismatch domainplanning.RecordPlanDraftRevision) {
		h.t.Helper()
		h.expectProblem(http.MethodGet, draftPath, writeOnly, nil, http.StatusForbidden, "insufficient_scope")
		for _, revision := range []domainplanning.RecordPlanDraftRevision{current, mismatch} {
			assertDeniedMutations(h, draftPath, readOnly, revision)
			assertDeniedMutations(h, draftPath, writeOnly, revision)
			h.expectProblem(http.MethodPost, draftPath+":preview", readOnly,
				domainplanning.PreviewRecordPlanDraftInput{Revision: revision}, http.StatusForbidden, "record_plan_draft_edit_forbidden")
			h.expectProblem(http.MethodPost, draftPath+":preview", writeOnly,
				domainplanning.PreviewRecordPlanDraftInput{Revision: revision}, http.StatusForbidden, "insufficient_scope")
		}
	}
	assertInstallationCompleteDenials := func(h configurationHTTP, revision domainplanning.RecordPlanDraftRevision) {
		h.t.Helper()
		review := domainplanning.PreviewRecordPlanDraftInput{Revision: revision}
		h.expectProblem(http.MethodPost, draftPath+":reset", readWrite, domainplanning.ResetRecordPlanDraftInput{Revision: revision},
			http.StatusForbidden, "record_plan_draft_edit_forbidden")
		h.expectProblem(http.MethodPost, draftPath+":preview", readWrite, review,
			http.StatusForbidden, "record_plan_draft_edit_forbidden")
		h.expectProblem(http.MethodPost, draftPath+":publish", readWrite,
			domainplanning.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: review, PreviewHash: placeholderHash},
			http.StatusForbidden, "record_plan_draft_publish_forbidden")
	}

	empty := readDraft(readWrite)
	emptyForReader := readDraft(readOnly)
	emptyForAdmin := readDraft(world.owner)
	if len(empty.Revision) != 64 || !empty.CanEdit || empty.CanPublish || empty.CanReset || len(empty.Changes) != 0 {
		t.Fatalf("unexpected initial draft for the installation editor: %+v", empty)
	}
	if len(emptyForReader.Revision) != 64 || emptyForReader.CanEdit || emptyForReader.CanPublish ||
		emptyForReader.CanReset || len(emptyForReader.Changes) != 0 {
		t.Fatalf("read-only token has draft mutation capabilities: %+v", emptyForReader)
	}
	if !emptyForAdmin.CanEdit || !emptyForAdmin.CanPublish || !emptyForAdmin.CanReset {
		t.Fatalf("direct project administrator lost complete draft capabilities: %+v", emptyForAdmin)
	}
	mismatch := domainplanning.RecordPlanDraftRevision(placeholderHash)
	t.Run("absent head", func(t *testing.T) {
		h := h
		h.t = t
		assertScopeDenials(h, empty.Revision, mismatch)
		assertInstallationCompleteDenials(h, empty.Revision)
		assertInstallationCompleteDenials(h, mismatch)
		reset := configurationHTTPDecode[domainplanning.RecordPlanDraft](h, http.MethodPost, draftPath+":reset", world.owner,
			domainplanning.ResetRecordPlanDraftInput{Revision: emptyForAdmin.Revision}, http.StatusOK)
		if !reflect.DeepEqual(reset, emptyForAdmin) {
			t.Fatalf("reset should keep an empty draft unchanged: %+v", reset)
		}
		review := domainplanning.PreviewRecordPlanDraftInput{Revision: emptyForAdmin.Revision}
		h.expectProblem(http.MethodPost, draftPath+":preview", world.owner, review, http.StatusBadRequest, "invalid_record_plan_draft")
		h.expectProblem(http.MethodPost, draftPath+":publish", world.owner,
			domainplanning.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: review, PreviewHash: placeholderHash},
			http.StatusBadRequest, "invalid_record_plan_draft")
	})
	t.Run("absent root", func(t *testing.T) {
		h := h
		h.t = t
		assertDeniedMutations(h, missingDraftPath, readOnly, empty.Revision)
		assertDeniedMutations(h, missingDraftPath, writeOnly, empty.Revision)
		h.expectProblem(http.MethodGet, missingDraftPath, writeOnly, nil, http.StatusForbidden, "insufficient_scope")
	})

	taskRow := "record:" + task.ID
	adminOnlyAssignees := []string{world.admin.MemberID}
	adminStaged := configurationHTTPDecode[domainplanning.RecordPlanDraft](h, http.MethodPatch, draftPath, world.owner,
		domainplanning.SaveRecordPlanDraftInput{Revision: emptyForAdmin.Revision, Changes: []domainplanning.RecordPlanDraftEdit{{
			RowID: taskRow, Assignees: &adminOnlyAssignees,
		}}}, http.StatusOK)
	if len(adminStaged.Changes) != 1 || !reflect.DeepEqual(adminStaged.Changes[0].Assignees, &adminOnlyAssignees) {
		t.Fatal("administrator fixture did not stage the protected assignee slot")
	}
	if read := readDraft(readWrite); !reflect.DeepEqual(read, empty) {
		t.Fatalf("installation observed an inaccessible slot on a visible task: %+v", read)
	}
	populated := saveDraft(empty.Revision, firstDay)
	if populated.Revision == empty.Revision || len(populated.Changes) != 1 || populated.Changes[0].Assignees != nil {
		t.Fatalf("both-scope save did not stage the visible task: %+v", populated)
	}
	t.Run("populated head", func(t *testing.T) {
		h := h
		h.t = t
		assertScopeDenials(h, populated.Revision, empty.Revision)
		assertInstallationCompleteDenials(h, populated.Revision)
		assertInstallationCompleteDenials(h, empty.Revision)
		h.expectProblem(http.MethodPatch, draftPath, readWrite,
			domainplanning.SaveRecordPlanDraftInput{Revision: empty.Revision, Changes: changes(secondDay)}, http.StatusConflict, "stale_record_plan_draft_revision")
		h.expectProblem(http.MethodPost, draftPath+":reset", world.owner,
			domainplanning.ResetRecordPlanDraftInput{Revision: emptyForAdmin.Revision}, http.StatusConflict, "stale_record_plan_draft_revision")
	})
	if read := readDraft(readOnly); !reflect.DeepEqual(read, emptyForReader) {
		t.Fatalf("read-only token observed a staged draft: %+v", read)
	}
	if read := readDraft(readWrite); !reflect.DeepEqual(read, populated) {
		t.Fatalf("rejected commands disturbed the current draft: %+v", read)
	}
	adminDraft := readDraft(world.owner)
	if len(adminDraft.Changes) != 1 || !reflect.DeepEqual(adminDraft.Changes[0].Assignees, &adminOnlyAssignees) ||
		adminDraft.Changes[0].Dates == nil || adminDraft.Changes[0].Dates.StartDate != firstDay {
		t.Fatal("installation save lost the protected slot on the same task")
	}
	adminDraft = configurationHTTPDecode[domainplanning.RecordPlanDraft](h, http.MethodPatch, draftPath, world.owner,
		domainplanning.SaveRecordPlanDraftInput{Revision: adminDraft.Revision, Changes: []domainplanning.RecordPlanDraftEdit{{
			RowID: taskRow, Revert: []string{"assignees"},
		}}}, http.StatusOK)
	if read := readDraft(readWrite); !reflect.DeepEqual(read, populated) {
		t.Fatalf("installation observed the removal of an inaccessible slot: %+v", read)
	}
	review := domainplanning.PreviewRecordPlanDraftInput{Revision: adminDraft.Revision}
	preview := configurationHTTPDecode[domainplanning.RecordPlanDraftPreview](h, http.MethodPost, draftPath+":preview", world.owner, review, http.StatusOK)
	if preview.PreviewHash == "" || preview.Revision != adminDraft.Revision {
		t.Fatalf("administrator preview did not return a current publication proof: %+v", preview)
	}
	publication := domainplanning.PublishRecordPlanDraftInput{PreviewRecordPlanDraftInput: review, PreviewHash: preview.PreviewHash}
	h.expectProblem(http.MethodPost, draftPath+":publish", writeOnly, publication, http.StatusForbidden, "insufficient_scope")
	h.expectProblem(http.MethodPost, draftPath+":publish", readWrite, publication, http.StatusForbidden, "record_plan_draft_publish_forbidden")
	published := configurationHTTPDecode[domainplanning.RecordPlanDraftPublishResult](h, http.MethodPost, draftPath+":publish", world.owner,
		publication, http.StatusOK)
	if published.ChangedCount != 1 || published.Revision == adminDraft.Revision {
		t.Fatalf("administrator publication failed to advance the draft: %+v", published)
	}
	saveDraft(readDraft(readWrite).Revision, secondDay)
	populatedAgain := readDraft(world.owner)
	reset := configurationHTTPDecode[domainplanning.RecordPlanDraft](h, http.MethodPost, draftPath+":reset", world.owner,
		domainplanning.ResetRecordPlanDraftInput{Revision: populatedAgain.Revision}, http.StatusOK)
	if reset.Revision == populatedAgain.Revision || len(reset.Changes) != 0 {
		t.Fatalf("administrator reset did not clear only the draft: %+v", reset)
	}
	plan := configurationHTTPDecode[domainplanning.RecordPlan](h, http.MethodGet, planPath, readWrite, nil, http.StatusOK)
	for _, row := range plan.Rows {
		if row.RecordID == task.ID && row.Kind == "task" && row.Schedule != nil &&
			row.Schedule.StartDate == firstDay && row.Schedule.DueDate == firstDay {
			return
		}
	}
	t.Fatal("published schedule was not retained after the draft reset")
}
