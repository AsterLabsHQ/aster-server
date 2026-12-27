package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	crossspaceapi "github.com/AsterLabsHQ/aster-server/internal/service/crossspace"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
)

func TestWorkItemConfigurationHTTPOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	db := workItemConfigurationHTTPDB(t, ctx)
	identity := newIdentityTestService(db)
	crossSpace := datafixture.NewCrossSpaceService(db)

	tenant, err := identity.CreateTenant(ctx, identitydata.CreateTenantInput{
		Slug: "delivery-acceptance", Name: "软件交付组织", OwnerLogin: "delivery-admin", OwnerName: "交付管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	admin := testworld.Actor{TenantID: tenant.TenantID, MemberID: tenant.MemberID}
	authFor := func(memberID string) string {
		t.Helper()
		principal := testworld.Actor{TenantID: admin.TenantID, MemberID: memberID}
		issued, err := identity.IssueMemberAccessToken(ctx, identityTestSubject(t, principal), memberID, identitybiz.IssueMemberAccessTokenInput{Name: "HTTP acceptance"})
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + issued.Token
	}
	adminAuth := authFor(admin.MemberID)
	handler := kratoshttp.NewServer(kratoshttp.Timeout(10 * time.Second))
	planningTx := platformdb.NewTxManager(db)
	if err := api.Register(handler, tenantHTTPConfig(db, api.Config{
		Identity: identity, Definition: newDefinitionTestService(db, identity),
		OpenPlatform:  newOpenPlatformTestService(db),
		Planning:      planningbiz.NewUsecase(datafixture.NewPlanningService(planningTx, nil)),
		CrossSpace:    crossspaceapi.NewService(crossSpace),
		ViewsWrite:    newViewsTestService(db),
		WorkItemQuery: datafixture.NewWorkItemQueryReader(db),
		WorkItem:      newWorkItemTestService(db),
	}, identity)); err != nil {
		t.Fatal(err)
	}
	server := orgHTTPTestServer(t, handler, identity, tenant.TenantID)
	defer server.Close()
	h := configurationHTTP{t, ctx, server}
	const spaces = "/open/v1/spaces"
	const projects = "/open/v1/projects"
	const templates = "/open/v1/templates"
	for _, path := range []string{spaces, projects, templates + "/drafts"} {
		list := configurationHTTPDecode[struct{ Items []json.RawMessage }](h, http.MethodGet, path, adminAuth, nil, http.StatusOK)
		if len(list.Items) != 0 {
			t.Fatalf("fresh tenant contained preconfigured business objects at %s", path)
		}
	}
	catalog := configurationHTTPDecode[struct{ Items []configmodel.Template }](h, http.MethodGet, templates, adminAuth, nil, http.StatusOK)
	if slices.ContainsFunc(catalog.Items, func(template configmodel.Template) bool { return template.SpaceID != "" }) {
		t.Fatal("fresh tenant contained a tenant-authored published template")
	}
	createMember := func(name, login string) identitybiz.TenantMember {
		t.Helper()
		return configurationHTTPDecode[identitybiz.TenantMember](h, http.MethodPost, "/open/v1/tenant/members", adminAuth,
			identitybiz.CreateTenantMemberInput{Kind: "human", Name: name, Login: login}, http.StatusCreated)
	}
	member := createMember("研发协作者", "delivery-editor")
	memberAuth := authFor(member.ID)
	outsiderAuth := authFor(createMember("空间外成员", "delivery-outsider").ID)
	reviewGroup := configurationHTTPDecode[identitymodel.TenantPermissionGroup](h, http.MethodPost, "/open/v1/tenant/permission-groups", adminAuth,
		identitybiz.CreateTenantPermissionGroupInput{Name: "保密交付评审组", MemberIDs: []string{admin.MemberID}}, http.StatusCreated)
	createSpace := func(name string) definitionmodel.Space {
		t.Helper()
		return configurationHTTPDecode[definitionmodel.Space](h, http.MethodPost, spaces, adminAuth, map[string]string{"name": name}, http.StatusCreated)
	}
	engineering := createSpace("软件研发")
	operations := createSpace("发布运营")
	engineeringPath, operationsPath := spaces+"/"+engineering.ID, spaces+"/"+operations.ID
	first := configurationHTTPDecode[definitionmodel.Project](h, http.MethodPost, projects, adminAuth,
		configmodel.CreateProjectInput{Name: "客户端迭代", SpaceID: engineering.ID}, http.StatusCreated)
	firstDefinition := h.definitionDraft(adminAuth, first.ID)
	initial := firstDefinition.read().Configuration
	if len(initial.Types)+len(initial.Fields)+len(initial.Forms)+len(initial.Workflows)+len(initial.Roles)+len(initial.Relations) != 0 {
		t.Fatalf("blank project did not start with an empty definition: %+v", initial)
	}
	engineeringConfig := workItemDeliveryDefinition("engineering", "研发任务", "填写这项研发任务的交付状态。")
	engineeringConfig.Fields = append(engineeringConfig.Fields, configmodel.ProjectField{ID: groupReviewFieldID, Key: groupReviewFieldID,
		Name: "评审组结果", Kind: "select", Options: []crossspacemodel.CandidateFieldOption{{ID: "review-complete", Label: "内部通过"}}})
	engineeringConfig.Types[0].FieldBindings = append(engineeringConfig.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: groupReviewFieldID, ReadGroupIDs: []string{reviewGroup.ID}})
	engineeringConfig.Types = append(engineeringConfig.Types, configmodel.ProjectWorkItemType{ID: groupReviewTypeID, Key: groupReviewTypeID,
		Name: "受限评审事项", ReadGroupIDs: []string{reviewGroup.ID}, FieldBindings: []configmodel.ProjectFieldBinding{}, RoleIDs: []string{},
		WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow"})
	engineeringConfig.Fields = append(engineeringConfig.Fields,
		configmodel.ProjectField{ID: releasePackageFieldID, Key: "release-channel", Name: "发布通道",
			Kind: "select", Options: []crossspacemodel.CandidateFieldOption{{ID: "package-ready", Label: "预生产"}, {ID: "package-waiting", Label: "待分配"}}},
		configmodel.ProjectField{ID: releasePackageRankID, Key: releasePackageRankKey, Name: "内部打包顺序", Kind: "number"})
	engineeringConfig.Workflows = append(engineeringConfig.Workflows, configmodel.ProjectWorkflow{ID: "package-flow", Key: "package-flow", Name: "发布包流程",
		InitialStatusID: "package-queued", Statuses: []configmodel.WorkflowStatus{
			{ID: "package-queued", Name: "待打包", Category: "todo"}, {ID: "package-complete", Name: "打包完毕", Category: "done"},
		}, Transitions: []configmodel.ProjectWorkflowTransition{{From: "package-queued", To: "package-complete"}}})
	engineeringConfig.Types = append(engineeringConfig.Types, configmodel.ProjectWorkItemType{ID: releasePackageTypeID, Key: releasePackageTypeID, Name: "发布包",
		RoleIDs: []string{}, WorkflowIDs: []string{"package-flow"}, DefaultWorkflowID: "package-flow",
		FieldBindings: []configmodel.ProjectFieldBinding{
			{FieldID: releasePackageFieldID}, {FieldID: "private-engineering"}, {FieldID: groupReviewFieldID, ReadGroupIDs: []string{reviewGroup.ID}},
			{FieldID: releasePackageRankID, ReadGroupIDs: []string{reviewGroup.ID}},
		},
		VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "private-package", Name: "保密发布包", Match: "all", Participants: true,
			Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "private-engineering", Operator: "equals", Value: json.RawMessage(`true`)}},
		}},
	})
	addWorkItemDeliveryRelationshipView(&engineeringConfig)
	firstDefinition.publish(firstDefinition.save(engineeringConfig))
	sibling := h.createDefinedProject(adminAuth, configmodel.CreateProjectInput{Name: "同配置独立项目", SpaceID: engineering.ID}, engineeringConfig)

	template := configurationHTTPDecode[configmodel.Template](h, http.MethodPost, templates, adminAuth,
		configmodel.CreateTemplateInput{Name: "发布模板", SpaceID: operations.ID, DraftOnly: true}, http.StatusCreated)
	templateDraftPath := templates + "/" + template.ID + "/draft"
	templateDraft := configurationHTTPDecode[configmodel.ProjectTemplateDraft](h, http.MethodGet, templateDraftPath, adminAuth, nil, http.StatusOK)
	if templateDraft.Definition == nil || len(templateDraft.Definition.Types) != 0 {
		t.Fatal("blank template did not start with its own empty definition draft")
	}
	operationsConfig := workItemDeliveryDefinition("operations", "发布检查", "填写发布检查的交付状态。")
	for _, field := range []configmodel.ProjectField{
		{ID: operationsApprovalFieldID, Key: operationsApprovalFieldKey, Name: "发布批准状态", Kind: "select",
			Options: []crossspacemodel.CandidateFieldOption{{ID: "approval-ready", Label: "发布就绪"}, {ID: "approval-waiting", Label: "暂缓"}}},
		{ID: operationsRolloutFieldID, Key: operationsRolloutFieldKey, Name: "上线准备状态", Kind: "select",
			Options: []crossspacemodel.CandidateFieldOption{{ID: "rollout-open", Label: "可上线"}, {ID: "rollout-hold", Label: "暂停上线"}}},
	} {
		operationsConfig.Fields = append(operationsConfig.Fields, field)
		operationsConfig.Types[0].FieldBindings = append(operationsConfig.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: field.ID})
		for i := range operationsConfig.Forms {
			operationsConfig.Forms[i].Fields = append(operationsConfig.Forms[i].Fields, configmodel.ProjectFormField{FieldID: field.ID})
		}
	}
	const templateViewID, templateSourceID = "ready-release-checks", "typed-operations"
	operationsConfig.Forms[1].DetailLayout = &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{
		ID: "checks", Name: "发布事项",
		Groups: []configmodel.ProjectDetailLayoutGroup{{ID: "fields", Name: "详情", FieldIDs: []string{
			"state-operations", "notes-operations", "private-operations", "rank-operations", operationsApprovalFieldID, operationsRolloutFieldID,
		}}},
		RelatedViews: []configmodel.ProjectDetailRelatedView{{
			ID: templateViewID, Name: "就绪检查", Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
			Sources: []configmodel.ProjectDetailRelatedViewSource{{
				ID: templateSourceID, Name: "已就绪的发布检查", TypeID: "ticket-operations",
				Filter: &viewsmodel.RecordQueryFilter{FieldID: "state-operations", Operator: "eq", Value: json.RawMessage(`"done-operations"`)},
			}},
		}},
	}}}
	templateDraft = configurationHTTPDecode[configmodel.ProjectTemplateDraft](h, http.MethodPut, templateDraftPath, adminAuth,
		configmodel.SaveProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision, Name: template.Name, Definition: &operationsConfig}, http.StatusOK)
	templateRelease := configurationHTTPDecode[configmodel.ProjectTemplateRelease](h, http.MethodPost, templateDraftPath+":publish", adminAuth,
		map[string]int64{"draftRevision": templateDraft.DraftRevision}, http.StatusOK)
	second := configurationHTTPDecode[definitionmodel.Project](h, http.MethodPost, projects, adminAuth,
		configmodel.CreateProjectInput{Name: "发布验收", SpaceID: operations.ID, TemplateID: template.ID, TemplateRevision: templateRelease.Revision}, http.StatusCreated)
	listed := configurationHTTPDecode[struct{ Items []definitionmodel.Project }](h, http.MethodGet, projects, adminAuth, nil, http.StatusOK)
	if !slices.ContainsFunc(listed.Items, func(project definitionmodel.Project) bool {
		return project.ID == second.ID && project.TemplateID == template.ID && project.TemplateRevision == templateRelease.Revision
	}) {
		t.Fatalf("template project did not record its template source: %+v", listed.Items)
	}

	firstPath, secondPath := projects+"/"+first.ID, projects+"/"+second.ID
	h.request(http.MethodPut, firstPath+"/members/"+member.ID, adminAuth, map[string]string{"role": "editor"}, http.StatusOK)
	h.request(http.MethodPut, secondPath+"/members/"+member.ID, adminAuth, map[string]string{"role": "viewer"}, http.StatusOK)
	siblingPath := projects + "/" + sibling.ID
	h.request(http.MethodPut, siblingPath+"/members/"+member.ID, adminAuth, map[string]string{"role": "viewer"}, http.StatusOK)
	createFormPath := firstPath + "/record-types/ticket-engineering/create-form"
	createForm := configurationHTTPDecode[workitemmodel.RecordForm](h, http.MethodGet, createFormPath, memberAuth, nil, http.StatusOK)
	assertWorkItemConfigurationHelp(t, createForm, "engineering", "填写这项研发任务的交付状态。", false)
	templateCreateForm := configurationHTTPDecode[workitemmodel.RecordForm](h, http.MethodGet, secondPath+"/record-types/ticket-operations/create-form", adminAuth, nil, http.StatusOK)
	assertWorkItemConfigurationHelp(t, templateCreateForm, "operations", "填写发布检查的交付状态。", true)

	createRecord := func(path, kind, title string, values map[string]json.RawMessage) workitembiz.WorkItemSnapshot {
		t.Helper()
		record := configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPost, path+"/records", adminAuth,
			workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, Values: values}, http.StatusCreated)
		if !workitemmodel.ValidWorkItemID(record.ID) || record.Status != "queued" {
			t.Fatalf("new record did not use the configured workflow and native identity: %+v", record)
		}
		return record
	}
	values := func(namespace, state string, private bool) map[string]json.RawMessage {
		fields := map[string]json.RawMessage{
			"state-" + namespace: json.RawMessage(`"` + state + `-` + namespace + `"`), "notes-" + namespace: json.RawMessage(`"内部记录"`),
		}
		if private {
			fields["private-"+namespace] = json.RawMessage(`true`)
		}
		if namespace == "operations" {
			fields[operationsApprovalFieldID] = json.RawMessage(`"approval-waiting"`)
			fields[operationsRolloutFieldID] = json.RawMessage(`"rollout-hold"`)
			if state == "done" {
				fields[operationsApprovalFieldID] = json.RawMessage(`"approval-ready"`)
				fields[operationsRolloutFieldID] = json.RawMessage(`"rollout-open"`)
			}
		}
		return fields
	}
	anchor := createRecord(firstPath, "feature", "发布准备", nil)
	anchorPath := firstPath + "/records/" + anchor.ID
	viewPath := anchorPath + "/related-views/delivery-checklist"
	options := configurationHTTPDecode[workitembiz.RecordLinkViewCreateOptions](h, http.MethodGet, viewPath+"/sources/engineering/create-options", memberAuth, nil, http.StatusOK)
	if options.TypeID != "ticket-engineering" || options.ExpectedConfigRevision != createForm.ConfigRevision ||
		len(options.Workflows) != 1 || options.Workflows[0].ID != "delivery-flow" || options.DefaultWorkflowID != "delivery-flow" ||
		options.InitialLink.RecordID != anchor.ID || options.InitialLink.RelationID != "feature-deliveries" || options.InitialLink.Direction != "reverse" ||
		options.InitialLink.ExpectedFormID != "feature-detail" || !options.InitialLink.ExpectedAnchorRevision.Valid() {
		t.Fatalf("create options did not retain the source scope and guarded anchor: %+v", options)
	}
	initialCreate := workitemmodel.CreateWorkItemInput{TypeID: options.TypeID, Title: "交付验收：错误流程", WorkflowID: "urgent-delivery-flow",
		Values:                 map[string]json.RawMessage{"state-engineering": json.RawMessage(`"done-engineering"`), "rank-engineering": json.RawMessage(`30.25`)},
		ExpectedConfigRevision: &options.ExpectedConfigRevision, InitialLinks: []workitemmodel.CreateRecordInitialLink{options.InitialLink},
	}
	h.expectProblem(http.MethodPost, firstPath+"/records", memberAuth, initialCreate, http.StatusConflict, "record_link_view_workflow_mismatch")
	initialCreate.Title, initialCreate.WorkflowID = "交付验收：客户端", options.DefaultWorkflowID
	local := configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPost, firstPath+"/records", memberAuth, initialCreate, http.StatusCreated)
	local = configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodGet, firstPath+"/records/"+local.ID, adminAuth, nil, http.StatusOK)
	local = configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPatch, firstPath+"/records/"+local.ID, adminAuth,
		workitembiz.UpdateWorkItemInput{Revision: local.Revision, Values: map[string]json.RawMessage{"notes-engineering": json.RawMessage(`"内部记录"`)}}, http.StatusOK)
	localFiltered := createRecord(firstPath, "ticket-engineering", "交付验收：延后任务", values("engineering", "later", false))
	private := createRecord(firstPath, "ticket-engineering", "交付验收：保密任务", values("engineering", "done", true))
	unlinked := createRecord(firstPath, "ticket-engineering", "Unlinked engineering ticket", values("engineering", "done", false))
	otherProject := createRecord(siblingPath, "ticket-engineering", "同类型独立项目任务", values("engineering", "done", false))
	h.request(http.MethodGet, siblingPath+"/records/"+otherProject.ID, memberAuth, nil, http.StatusOK)
	createPackage := func(title, option string, private bool) workitembiz.WorkItemSnapshot {
		t.Helper()
		fields := map[string]json.RawMessage{
			releasePackageFieldID: json.RawMessage(`"` + option + `"`), groupReviewFieldID: json.RawMessage(`"review-complete"`),
			releasePackageRankID: json.RawMessage(`10.5`),
		}
		if private {
			fields["private-engineering"] = json.RawMessage(`true`)
		}
		item := configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPost, firstPath+"/records", adminAuth,
			workitemmodel.CreateWorkItemInput{TypeID: releasePackageTypeID, Title: title, Values: fields}, http.StatusCreated)
		if item.Status != "package-queued" || string(item.Values[groupReviewFieldID]) != `"review-complete"` ||
			string(item.Values[releasePackageRankID]) != `10.5` {
			t.Fatalf("package did not use its own workflow or persist its confidential field: %+v", item)
		}
		return item
	}
	releasePackage := createPackage("发布包验收：预生产", "package-ready", false)
	createPackage("发布包验收：待分配", "package-waiting", false)
	createPackage("发布包验收：保密", "package-ready", true)
	createPackage("不在共享搜索范围的发布包", "package-ready", false)
	completedPackage := createPackage("发布包验收：已完成", "package-ready", false)
	completedStatus := "package-complete"
	h.request(http.MethodPatch, firstPath+"/records/"+completedPackage.ID, adminAuth,
		workitembiz.UpdateWorkItemInput{Revision: completedPackage.Revision, Status: &completedStatus}, http.StatusOK)
	remoteValues := values("operations", "done", false)
	remoteValues["rank-operations"] = json.RawMessage(`20.125`)
	remote := createRecord(secondPath, "ticket-operations", "交付验收：发布检查", remoteValues)
	remoteFiltered := createRecord(secondPath, "ticket-operations", "交付验收：延期检查", values("operations", "later", false))
	remotePrivate := createRecord(secondPath, "ticket-operations", "交付验收：独立模板保密检查", values("operations", "done", true))
	detail := configurationHTTPDecode[workitemmodel.RecordForm](h, http.MethodGet, firstPath+"/records/"+local.ID+"/detail-form", memberAuth, nil, http.StatusOK)
	assertWorkItemConfigurationHelp(t, detail, "engineering", "填写这项研发任务的交付状态。", false)
	remoteDetail := configurationHTTPDecode[workitemmodel.RecordForm](h, http.MethodGet, secondPath+"/records/"+remote.ID+"/detail-form", memberAuth, nil, http.StatusOK)
	assertWorkItemConfigurationHelp(t, remoteDetail, "operations", "填写发布检查的交付状态。", false)

	for _, ticket := range []workitembiz.WorkItemSnapshot{localFiltered, private} {
		h.request(http.MethodPost, firstPath+"/links", adminAuth,
			workitemmodel.CreateLinkInput{RelationID: "feature-deliveries", SourceID: anchor.ID, TargetID: ticket.ID}, http.StatusCreated)
	}
	pending := configurationHTTPDecode[crossspacemodel.CrossSpaceRelation](h, http.MethodPost, engineeringPath+"/cross-space-relations", adminAuth,
		crossspacemodel.CreateCrossSpaceRelationInput{Name: "关联发布检查", ReverseName: "需求来源",
			Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: engineering.ID, ProjectID: first.ID, TypeID: "feature"},
			Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: operations.ID, ProjectID: second.ID, TypeID: "ticket-operations"}}, http.StatusCreated)
	relation := configurationHTTPDecode[crossspacemodel.CrossSpaceRelation](h, http.MethodPost, operationsPath+"/cross-space-relations/"+pending.ID+":accept", adminAuth,
		map[string]int64{"expectedRevision": pending.Revision}, http.StatusOK)
	savedBindings := configurationHTTPDecode[crossspacemodel.ProjectCrossSpaceFieldBindings](h, http.MethodPut, firstPath+"/cross-space-field-bindings", adminAuth,
		crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{ExpectedRevision: 0, Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{
			{TypeID: "feature", FieldID: "external-deliveries", RelationID: relation.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}},
		}}, http.StatusOK)
	readBindings := configurationHTTPDecode[crossspacemodel.ProjectCrossSpaceFieldBindings](h, http.MethodGet, firstPath+"/cross-space-field-bindings", adminAuth, nil, http.StatusOK)
	for _, result := range []crossspacemodel.ProjectCrossSpaceFieldBindings{savedBindings, readBindings} {
		if len(result.Bindings) != 1 || result.Bindings[0].CandidateScope == nil || !result.Bindings[0].CandidateScope.Empty() {
			t.Fatalf("expected unrestricted binding: %+v", result.Bindings)
		}
	}
	for _, ticket := range []workitembiz.WorkItemSnapshot{remote, remoteFiltered} {
		h.request(http.MethodPost, anchorPath+"/cross-space-links", adminAuth,
			crossspacemodel.CreateCrossSpaceRecordLinkInput{RelationID: relation.ID, TargetProjectID: second.ID, TargetRecordID: ticket.ID}, http.StatusCreated)
	}
	page := configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodGet, viewPath, memberAuth, nil, http.StatusOK)
	assertWorkItemConfigurationRelatedRows(t, page, local.ID, remote.ID)
	h.expectProblem(http.MethodGet, viewPath, outsiderAuth, nil, http.StatusNotFound, "project_not_found")
	typedViewPath := anchorPath + "/related-views/" + workItemConfigurationTypedViewID
	templateViewPath := secondPath + "/records/" + remoteFiltered.ID + "/related-views/" + templateViewID
	verifyTypeViews := func(identity string, templateAccessible bool) {
		assertWorkItemConfigurationTypedView(h, identity, typedViewPath, first.ID, local, unlinked)
		if !templateAccessible {
			h.expectProblem(http.MethodGet, templateViewPath, identity, nil, http.StatusNotFound, "project_not_found")
			return
		}
		templatePage := configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodGet, templateViewPath, identity, nil, http.StatusOK)
		if len(templatePage.Items) != 1 || templatePage.Items[0].RecordID != remote.ID || templatePage.Items[0].ProjectID != second.ID ||
			!slices.Equal(templatePage.Items[0].SourceIDs, []string{templateSourceID}) {
			t.Fatalf("independent template type source did not return its authorized ready work item: %+v", templatePage.Items)
		}
	}
	verifyTypeViews(memberAuth, true)
	templateAdmin := configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodGet, templateViewPath, adminAuth, nil, http.StatusOK)
	if len(templateAdmin.Items) != 2 || !slices.ContainsFunc(templateAdmin.Items, func(item workitemdata.RecordRelatedViewItem) bool {
		return item.RecordID == remotePrivate.ID && slices.Equal(item.SourceIDs, []string{templateSourceID})
	}) {
		t.Fatalf("administrator could not see the matching private template-source row: %+v", templateAdmin.Items)
	}
	assertWorkItemConfigurationTypedViewLayout(h, memberAuth, anchorPath)
	typedAdmin := configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodGet, typedViewPath, adminAuth, nil, http.StatusOK)
	if len(typedAdmin.Items) != 3 || !slices.ContainsFunc(typedAdmin.Items, func(item workitemdata.RecordRelatedViewItem) bool {
		return item.RecordID == private.ID && slices.Contains(item.SourceIDs, workItemConfigurationTypedSourceID)
	}) {
		t.Fatalf("administrator could not see the otherwise restricted type-source row: %+v", typedAdmin.Items)
	}
	assertWorkItemConfigurationReadOnlySource(h, db, admin.TenantID, first.ID, firstPath, anchorPath, typedViewPath, memberAuth, options, unlinked)

	workItemConfigurationQueryAcceptance(h, adminAuth, memberAuth, first, second, local, releasePackage, remote, viewPath, verifyTypeViews, func() {
		config := firstDefinition.read().Configuration
		config.Fields[0].HelpText = "第二版研发交付状态说明。"
		draft := firstDefinition.save(config)
		pinned := configurationHTTPDecode[workitemmodel.RecordForm](h, http.MethodGet, createFormPath, memberAuth, nil, http.StatusOK)
		assertWorkItemConfigurationHelp(t, pinned, "engineering", "填写这项研发任务的交付状态。", false)
		firstDefinition.publish(draft)
		adopted := configurationHTTPDecode[workitemmodel.RecordForm](h, http.MethodGet, createFormPath, memberAuth, nil, http.StatusOK)
		assertWorkItemConfigurationHelp(t, adopted, "engineering", "第二版研发交付状态说明。", false)
		unchanged := configurationHTTPDecode[workitemmodel.RecordForm](h, http.MethodGet, secondPath+"/records/"+remote.ID+"/detail-form", memberAuth, nil, http.StatusOK)
		assertWorkItemConfigurationHelp(t, unchanged, "operations", "填写发布检查的交付状态。", false)
	})
}

const workItemConfigurationTypedViewID = "delivery-type-checklist"

const workItemConfigurationTypedSourceID = "typed-engineering"

const operationsApprovalFieldID = "approval-operations"

const operationsApprovalFieldKey = "release-approval"

const operationsRolloutFieldID = "rollout-operations"

const operationsRolloutFieldKey = "rollout-readiness"

const groupReviewFieldID = "group-review-field"

const groupReviewTypeID = "group-review-type"

const releasePackageTypeID = "release-package"

const releasePackageFieldID = "package-channel"

const releasePackageRankID = "package-rank"

const releasePackageRankKey = "packaging-priority"

const workItemQueryTypeKey = "delivery-ticket"

const workItemQueryChoiceKey = "readiness"

const workItemQueryChoiceLabel = "可交付"

func workItemDeliveryDefinition(namespace, ticketName, help string) configmodel.ProjectDefinition {
	ticket, state, notes, private, rank := "ticket-"+namespace, "state-"+namespace, "notes-"+namespace, "private-"+namespace, "rank-"+namespace
	return configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{{ID: ticket, Key: ticket, Name: ticketName,
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: state, Required: true}, {FieldID: notes, ReadRoleIDs: []string{"review-lead"}}, {FieldID: private}, {FieldID: rank}},
			RoleIDs:       []string{"review-lead"}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow",
			CreateFormID: "ticket-create", DetailFormID: "ticket-detail",
			VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "private-tickets", Name: "保密任务", Match: "all", Participants: true,
				Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: private, Operator: "equals", Value: json.RawMessage(`true`)}},
			}},
		}},
		Fields: []configmodel.ProjectField{
			{ID: state, Key: "delivery-state", Name: "交付状态", HelpText: help, Kind: "select", Options: []crossspacemodel.CandidateFieldOption{
				{ID: "done-" + namespace, Label: "发布就绪"}, {ID: "later-" + namespace, Label: "暂缓"},
			}},
			{ID: notes, Key: "review-notes", Name: "内部评审说明", HelpText: "仅评审负责人查看。", Kind: "text"},
			{ID: private, Key: "private-review", Name: "保密交付", Kind: "boolean"},
			{ID: rank, Key: "priority-" + namespace, Name: "交付顺序", Kind: "number"},
		},
		Roles:     []configmodel.ProjectRoleDefinition{{ID: "review-lead", Key: "review-lead", Name: "评审负责人"}},
		Relations: []configmodel.Relation{},
		Workflows: []configmodel.ProjectWorkflow{{ID: "delivery-flow", Key: "delivery-flow", Name: "交付流程", InitialStatusID: "queued",
			Statuses:    []configmodel.WorkflowStatus{{ID: "queued", Name: "待处理", Category: "todo"}, {ID: "released", Name: "已交付", Category: "done"}},
			Transitions: []configmodel.ProjectWorkflowTransition{{From: "queued", To: "released"}},
		}},
		Forms: []configmodel.ProjectForm{
			{ID: "ticket-create", Key: "ticket-create", Name: "新建交付工作项", TypeID: ticket, Context: "create", Fields: []configmodel.ProjectFormField{{FieldID: state}, {FieldID: notes}, {FieldID: private}, {FieldID: rank}}},
			{ID: "ticket-detail", Key: "ticket-detail", Name: "交付工作项详情", TypeID: ticket, Context: "detail", Fields: []configmodel.ProjectFormField{{FieldID: state}, {FieldID: notes}, {FieldID: private}, {FieldID: rank}}},
		},
	}
}

func addWorkItemDeliveryRelationshipView(config *configmodel.ProjectDefinition) {
	const slot, relation = "external-deliveries", "feature-deliveries"
	urgent := config.Workflows[0]
	urgent.ID, urgent.Key, urgent.Name = "urgent-delivery-flow", "urgent-delivery-flow", "紧急交付流程"
	config.Workflows = append(config.Workflows, urgent)
	config.Types[0].WorkflowIDs = append(config.Types[0].WorkflowIDs, urgent.ID)
	config.Types = append(config.Types, configmodel.ProjectWorkItemType{ID: "feature", Key: "feature", Name: "发布需求",
		FieldBindings: []configmodel.ProjectFieldBinding{}, RoleIDs: []string{}, WorkflowIDs: []string{"delivery-flow"}, DefaultWorkflowID: "delivery-flow",
		DetailFormID: "feature-detail", CrossSpaceFields: []configmodel.ProjectCrossSpaceFieldDefinition{{ID: slot, Name: "发布检查", Contexts: []string{"detail"}}}})
	config.Relations = append(config.Relations, configmodel.Relation{ID: relation, Name: "研发交付", ReverseName: "需求", SourceTypeID: "feature", TargetTypeID: "ticket-engineering"})
	config.AggregateFields = []configmodel.ProjectAggregateField{{ID: "delivery-status", Key: "delivery-status", Name: "交付状态", FieldKind: "select",
		Mappings: []configmodel.ProjectAggregateFieldMapping{{TypeID: "ticket-engineering", FieldID: "state-engineering"},
			{AnchorTypeID: "feature", CrossSpaceFieldID: slot, FieldKey: "delivery-state"}},
	}}
	view := configmodel.ProjectDetailRelatedView{ID: "delivery-checklist", Name: "发布检查列表",
		Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "project"}, {Kind: "aggregate", AggregateFieldID: "delivery-status"}},
		Sources: []configmodel.ProjectDetailRelatedViewSource{
			{ID: "engineering", Name: "研发任务", RelationID: relation, Direction: "outbound",
				WorkflowIDs: []string{"delivery-flow"},
				Filter:      &viewsmodel.RecordQueryFilter{FieldID: "state-engineering", Operator: "eq", Value: json.RawMessage(`"done-engineering"`)}},
			{ID: "operations", Name: "发布检查", CrossSpaceFieldID: slot,
				CrossSpaceFilter: &crossspacemodel.CrossSpaceRelatedViewFilter{FieldKey: "delivery-state", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"发布就绪"`)}},
		},
	}
	typedView := configmodel.ProjectDetailRelatedView{ID: workItemConfigurationTypedViewID, Name: "研发交付清单",
		Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "project"}},
		Sources: []configmodel.ProjectDetailRelatedViewSource{view.Sources[0],
			{ID: workItemConfigurationTypedSourceID, Name: "按类型取研发任务", TypeID: "ticket-engineering",
				WorkflowIDs: []string{"delivery-flow"}, Filter: view.Sources[0].Filter}},
	}
	config.Forms = append(config.Forms, configmodel.ProjectForm{ID: "feature-detail", Key: "feature-detail", Name: "需求详情", Context: "detail",
		TypeID: "feature", Fields: []configmodel.ProjectFormField{}, DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{
			{ID: "delivery", Name: "交付", Groups: []configmodel.ProjectDetailLayoutGroup{}, RelatedViews: []configmodel.ProjectDetailRelatedView{view, typedView}},
		}},
	})
}

func assertWorkItemConfigurationHelp(t *testing.T, form workitemmodel.RecordForm, namespace, help string, notesAllowed bool) {
	t.Helper()
	found := slices.ContainsFunc(form.Fields, func(field workitemmodel.RecordFormField) bool {
		return field.ID == "state-"+namespace && field.HelpText == help && field.Kind == "select" && field.Required
	})
	notes := slices.IndexFunc(form.Fields, func(field workitemmodel.RecordFormField) bool {
		return field.ID == "notes-"+namespace
	})
	if !found || (notes >= 0) != notesAllowed || (notesAllowed && form.Fields[notes].HelpText != "仅评审负责人查看。") {
		t.Fatalf("form %s did not project field help according to its definitions and access: %+v", form.ID, form.Fields)
	}
}

func assertWorkItemConfigurationRelatedRows(t *testing.T, page workitembiz.RecordRelatedViewPage, ids ...string) {
	t.Helper()
	if len(page.Items) != len(ids) || !slices.ContainsFunc(page.Columns, func(column workitemmodel.RecordRelatedViewColumn) bool {
		return column.ID == "delivery-status" && column.Name == "交付状态" && column.FieldKind == "select"
	}) {
		t.Fatalf("related view returned unexpected rows or aggregate column: %+v", page)
	}
	for _, id := range ids {
		if !slices.ContainsFunc(page.Items, func(item workitemdata.RecordRelatedViewItem) bool {
			return item.RecordID == id && item.DisplayValues["delivery-status"] == "发布就绪"
		}) {
			t.Fatalf("related view missing authorized row %s or label: %+v", id, page.Items)
		}
	}
}

func assertWorkItemConfigurationTypedView(h configurationHTTP, auth, viewPath, projectID string, linked, unlinked workitembiz.WorkItemSnapshot) {
	h.t.Helper()
	read := configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodGet, viewPath, auth, nil, http.StatusOK)
	sorted := configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodPost, viewPath+":query", auth,
		workitemmodel.RecordRelatedViewQuery{SortColumnID: "title", SortDirection: "asc"}, http.StatusOK)
	for _, page := range []workitembiz.RecordRelatedViewPage{read, sorted} {
		if len(page.Items) != 2 || page.NextCursor != "" {
			h.t.Fatalf("type and edge sources must yield exactly two distinct authorized rows: %+v", page.Items)
		}
		rows := map[string]workitemdata.RecordRelatedViewItem{page.Items[0].RecordID: page.Items[0], page.Items[1].RecordID: page.Items[1]}
		for id, sources := range map[string][]string{
			linked.ID:   {"engineering", workItemConfigurationTypedSourceID},
			unlinked.ID: {workItemConfigurationTypedSourceID},
		} {
			row := rows[id]
			if row.ProjectID != projectID || row.TypeID != "ticket-engineering" || !slices.Equal(row.SourceIDs, sources) {
				h.t.Fatalf("type source result escaped the project or lost source provenance: %+v", rows)
			}
		}
	}
	if sorted.Items[0].RecordID != unlinked.ID || read.OperationColumns != nil ||
		!slices.ContainsFunc(sorted.OperationColumns, func(column workitemmodel.RecordRelatedViewColumn) bool { return column.ID == "title" }) {
		h.t.Fatalf("sorted type view did not use query operations: %+v", sorted)
	}
}

func assertWorkItemConfigurationTypedViewLayout(h configurationHTTP, auth, anchorPath string) {
	h.t.Helper()
	type sourceDescriptor struct {
		ID         string          `json:"id"`
		RelationID string          `json:"relationId"`
		ReadOnly   bool            `json:"readOnly"`
		TypeID     json.RawMessage `json:"typeId"`
	}
	form := configurationHTTPDecode[struct {
		DetailLayout struct {
			Tabs []struct {
				RelatedViews []struct {
					ID      string             `json:"id"`
					Sources []sourceDescriptor `json:"sources"`
				} `json:"relatedViews"`
			} `json:"tabs"`
		} `json:"detailLayout"`
	}](h, http.MethodGet, anchorPath+"/detail-form", auth, nil, http.StatusOK)
	for _, tab := range form.DetailLayout.Tabs {
		for _, view := range tab.RelatedViews {
			if view.ID != workItemConfigurationTypedViewID {
				continue
			}
			typed := slices.IndexFunc(view.Sources, func(source sourceDescriptor) bool { return source.ID == workItemConfigurationTypedSourceID })
			edge := slices.IndexFunc(view.Sources, func(source sourceDescriptor) bool { return source.ID == "engineering" })
			if typed >= 0 && view.Sources[typed].ReadOnly && len(view.Sources[typed].TypeID) == 0 &&
				edge >= 0 && view.Sources[edge].RelationID == "feature-deliveries" && !view.Sources[edge].ReadOnly {
				return
			}
			h.t.Fatalf("runtime detail layout revealed type metadata or lost the source kind: %+v", view.Sources)
		}
	}
	h.t.Fatal("runtime detail layout omitted the authorized type-source view")
}

func assertWorkItemConfigurationReadOnlySource(h configurationHTTP, db *sql.DB, tenantID, projectID, projectPath, anchorPath,
	viewPath, auth string, options workitembiz.RecordLinkViewCreateOptions, unlinked workitembiz.WorkItemSnapshot) {
	h.t.Helper()
	counts := func() [3]int {
		h.t.Helper()
		var result [3]int
		err := db.QueryRowContext(h.ctx, `SELECT
			(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM record_links WHERE (tenant_id,project_id)=($1,$2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2))`, tenantID, projectID).
			Scan(&result[0], &result[1], &result[2])
		if err != nil {
			h.t.Fatal(err)
		}
		return result
	}
	before := counts()
	const unavailable = "record_link_view_not_found"
	query := "?" + url.Values{"viewId": {workItemConfigurationTypedViewID}, "sourceId": {workItemConfigurationTypedSourceID}}.Encode()
	sourcePath := viewPath + "/sources/" + workItemConfigurationTypedSourceID
	for _, path := range []string{anchorPath + "/links" + query, anchorPath + "/link-candidates" + query, sourcePath + "/create-options"} {
		h.expectProblem(http.MethodGet, path, auth, nil, http.StatusNotFound, unavailable)
	}
	edge := options.InitialLink
	edge.ViewID, edge.SourceID = workItemConfigurationTypedViewID, workItemConfigurationTypedSourceID
	h.expectProblem(http.MethodPost, anchorPath+"/links", auth, workitembiz.CreateRecordLinkFromViewInput{
		ViewID: edge.ViewID, SourceID: edge.SourceID, RecordID: unlinked.ID,
		ExpectedConfigRevision: options.ExpectedConfigRevision, ExpectedFormID: edge.ExpectedFormID, ExpectedAnchorRevision: edge.ExpectedAnchorRevision,
	}, http.StatusNotFound, unavailable)
	attach := map[string]any{
		"items": []crossspacemodel.RelatedViewAttachTarget{{ProjectID: projectID, RecordID: unlinked.ID}},
		"localGuard": map[string]any{
			"expectedConfigRevision": options.ExpectedConfigRevision, "expectedFormId": edge.ExpectedFormID,
			"expectedAnchorRevision": edge.ExpectedAnchorRevision,
		},
	}
	for _, suffix := range []string{":attach", ":preview-attach"} {
		h.expectProblem(http.MethodPost, sourcePath+suffix, auth, attach, http.StatusNotFound, unavailable)
	}
	h.expectProblem(http.MethodPost, projectPath+"/records", auth, workitemmodel.CreateWorkItemInput{
		TypeID: options.TypeID, WorkflowID: options.DefaultWorkflowID, Title: "只读来源不能创建",
		ExpectedConfigRevision: &options.ExpectedConfigRevision, InitialLinks: []workitemmodel.CreateRecordInitialLink{edge},
		Values: map[string]json.RawMessage{"state-engineering": json.RawMessage(`"done-engineering"`)},
	}, http.StatusNotFound, unavailable)
	if after := counts(); after != before {
		h.t.Fatalf("read-only source attempted to persist a record, edge or event: before %v, after %v", before, after)
	}
}

func workItemConfigurationChoiceQuery(h configurationHTTP, auth string, first, second definitionmodel.Project, admin bool) workitemquery.CrossProjectRecordQueryInput {
	h.t.Helper()
	query := workitemquery.CrossProjectRecordQueryInput{Limit: 1,
		Shared: &workitemquery.CrossProjectRecordSharedCriteria{TypeKeys: []string{workItemQueryTypeKey}, Search: "交付验收",
			Filter: &workitemquery.PortableFilter{FieldKey: workItemQueryChoiceKey, FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"可交付"`)}},
	}
	for _, source := range []struct {
		projectID, typeID, typeName, fieldID, fieldKey, fieldName, optionID, label, roleField string
	}{
		{first.ID, "ticket-engineering", "研发任务", "state-engineering", "delivery-state", "交付状态", "done-engineering", "发布就绪", "notes-engineering"},
		{second.ID, "ticket-operations", "发布检查", operationsRolloutFieldID, operationsRolloutFieldKey, "上线准备状态", "rollout-open", "可上线", "notes-operations"},
	} {
		schema := configurationHTTPDecode[workitembiz.ProjectRecordSchema](h, http.MethodGet,
			"/open/v1/projects/"+source.projectID+"/record-schema", auth, nil, http.StatusOK)
		typeIndex := slices.IndexFunc(schema.Types, func(kind workitemdata.RecordSchemaType) bool { return kind.ID == source.typeID })
		if typeIndex < 0 || schema.ConfigRevision < 1 {
			h.t.Fatalf("record schema omitted its configured type or revision: %+v", schema)
		}
		kind := schema.Types[typeIndex]
		fieldIndex := slices.IndexFunc(kind.Fields, func(field configmodel.Field) bool { return field.ID == source.fieldID })
		if kind.Key != source.typeID || kind.Name != source.typeName || fieldIndex < 0 || !slices.Contains(kind.PublicFilterFieldIDs, source.fieldID) {
			h.t.Fatalf("record schema omitted public query metadata: %+v", kind)
		}
		if hasRoleField := slices.ContainsFunc(kind.Fields, func(field configmodel.Field) bool { return field.ID == source.roleField }); hasRoleField != admin {
			h.t.Fatalf("record schema disclosed or omitted a role-only field: %+v", kind.Fields)
		}
		if source.projectID == first.ID {
			hasGroupType := slices.ContainsFunc(schema.Types, func(kind workitemdata.RecordSchemaType) bool { return kind.ID == groupReviewTypeID })
			hasGroupField := slices.ContainsFunc(kind.Fields, func(field configmodel.Field) bool { return field.ID == groupReviewFieldID })
			if hasGroupType != admin || hasGroupField != admin {
				h.t.Fatalf("record schema disclosed or omitted group-restricted metadata: %+v", schema.Types)
			}
		}
		field := kind.Fields[fieldIndex]
		option := slices.IndexFunc(field.Options, func(option crossspacemodel.CandidateFieldOption) bool { return option.ID == source.optionID })
		if field.Key != source.fieldKey || field.Name != source.fieldName || field.Kind != "select" ||
			option < 0 || field.Options[option].Label != source.label {
			h.t.Fatalf("record schema did not preserve the native field key and option label: %+v", field)
		}
		mapping := workitemquery.CrossProjectRecordFieldMapping{FieldKey: workItemQueryChoiceKey, ProjectFieldKey: field.Key,
			OptionMappings: []workitemquery.CrossProjectRecordOptionMapping{{Label: workItemQueryChoiceLabel, ProjectLabel: field.Options[option].Label}}}
		if source.projectID == second.ID {
			mapping.TypeKey = kind.Key
		}
		query.Projects = append(query.Projects, workitemquery.CrossRecordProjectQuery{ProjectID: source.projectID,
			TypeMappings:  []workitemquery.CrossProjectRecordTypeMapping{{TypeKey: workItemQueryTypeKey, ProjectTypeKey: kind.Key}},
			FieldMappings: []workitemquery.CrossProjectRecordFieldMapping{mapping},
		})
	}
	return query
}

func workItemConfigurationLocalTypeQuery(h configurationHTTP, auth string, first, second definitionmodel.Project,
	local, releasePackage, remote workitembiz.WorkItemSnapshot) workitemquery.CrossProjectRecordQueryInput {
	h.t.Helper()
	makeTypeQuery := func(schema workitembiz.ProjectRecordSchema, item workitembiz.WorkItemSnapshot, fieldID, label, protectedFieldID string) workitemquery.CrossProjectRecordTypeQuery {
		h.t.Helper()
		typeIndex := slices.IndexFunc(schema.Types, func(kind workitemdata.RecordSchemaType) bool { return kind.ID == item.TypeID })
		if typeIndex < 0 {
			h.t.Fatalf("record schema omitted type %s: %+v", item.TypeID, schema)
		}
		kind := schema.Types[typeIndex]
		fieldIndex := slices.IndexFunc(kind.Fields, func(field configmodel.Field) bool { return field.ID == fieldID })
		if fieldIndex < 0 || !slices.Contains(kind.PublicFilterFieldIDs, fieldID) ||
			slices.ContainsFunc(kind.Fields, func(field configmodel.Field) bool {
				return field.ID == protectedFieldID || field.ID == releasePackageRankID
			}) {
			h.t.Fatalf("record schema returned incorrect field visibility for %s: %+v", item.TypeID, kind)
		}
		field := kind.Fields[fieldIndex]
		optionIndex := slices.IndexFunc(field.Options, func(option crossspacemodel.CandidateFieldOption) bool { return option.Label == label })
		statusAvailable := slices.ContainsFunc(kind.Workflows, func(workflow workitemdata.RecordSchemaWorkflow) bool {
			return slices.ContainsFunc(workflow.Statuses, func(status configmodel.WorkflowStatus) bool { return status.ID == item.Status })
		})
		if optionIndex < 0 || !statusAvailable {
			h.t.Fatalf("record schema omitted native filter choice %q or the work item status: %+v", label, kind)
		}
		optionValue, err := json.Marshal(field.Options[optionIndex].ID)
		if err != nil {
			h.t.Fatal(err)
		}
		return workitemquery.CrossProjectRecordTypeQuery{TypeID: kind.ID, Query: workitemquery.RecordQueryInput{
			StatusIDs: []string{item.Status},
			Filter:    &workitemquery.RecordQueryFilter{FieldID: field.ID, Operator: "eq", Value: optionValue},
			FieldIDs:  &[]string{field.ID, protectedFieldID},
		}}
	}
	readSchema := func(projectID string) workitembiz.ProjectRecordSchema {
		h.t.Helper()
		return configurationHTTPDecode[workitembiz.ProjectRecordSchema](h, http.MethodGet,
			"/open/v1/projects/"+projectID+"/record-schema", auth, nil, http.StatusOK)
	}
	engineering, operations := readSchema(first.ID), readSchema(second.ID)
	ticketQuery := makeTypeQuery(engineering, local, "state-engineering", "发布就绪", "notes-engineering")
	packageQuery := makeTypeQuery(engineering, releasePackage, releasePackageFieldID, "预生产", groupReviewFieldID)
	operationsQuery := makeTypeQuery(operations, remote, "state-operations", "发布就绪", "notes-operations").Query
	operationsQuery.TypeIDs = []string{remote.TypeID}
	return workitemquery.CrossProjectRecordQueryInput{
		Limit: 1, Shared: &workitemquery.CrossProjectRecordSharedCriteria{Search: "验收"},
		Projects: []workitemquery.CrossRecordProjectQuery{
			{ProjectID: first.ID, TypeQueries: []workitemquery.CrossProjectRecordTypeQuery{ticketQuery, packageQuery}},
			{ProjectID: second.ID, Query: operationsQuery},
		},
	}
}

func assertWorkItemConfigurationLocalTypePages(h configurationHTTP, auth string, input workitemquery.CrossProjectRecordQueryInput,
	canEditEngineering bool, local, releasePackage, remote workitembiz.WorkItemSnapshot, orderedIDs ...string) workitemquery.CrossProjectRecordQueryInput {
	h.t.Helper()
	type expectedRow struct {
		item      workitembiz.WorkItemSnapshot
		projectID string
		fieldID   string
		canEdit   bool
	}
	engineeringID := input.Projects[0].ProjectID
	rows := []expectedRow{
		{releasePackage, engineeringID, releasePackageFieldID, canEditEngineering},
		{local, engineeringID, "state-engineering", canEditEngineering},
	}
	if len(input.Projects) == 2 {
		rows = append([]expectedRow{{remote, input.Projects[1].ProjectID, "state-operations", false}}, rows...)
	}
	if len(orderedIDs) != 0 {
		if len(orderedIDs) != len(rows) {
			h.t.Fatalf("expected order has %d IDs for %d rows", len(orderedIDs), len(rows))
		}
		slices.SortFunc(rows, func(a, b expectedRow) int {
			return slices.Index(orderedIDs, a.item.ID) - slices.Index(orderedIDs, b.item.ID)
		})
	}
	continuation := input
	for i, expected := range rows {
		page := configurationHTTPDecode[workitemquery.CrossProjectRecordQueryPage](h, http.MethodPost, "/open/v1/records:query", auth, input, http.StatusOK)
		if len(page.Items) != 1 || len(page.ProjectRevisions) != len(input.Projects) ||
			(page.NextCursor != "") != (i < len(rows)-1) {
			h.t.Fatalf("independent type clauses produced an incorrect page %d: %+v", i+1, page)
		}
		for _, project := range input.Projects {
			if !slices.ContainsFunc(page.ProjectRevisions, func(revision workitemquery.CrossRecordProjectRevision) bool {
				return revision.ProjectID == project.ProjectID && revision.ConfigRevision > 0
			}) {
				h.t.Fatalf("independent type clauses omitted the project's configuration revision: %+v", page.ProjectRevisions)
			}
		}
		row, want := page.Items[0], expected.item
		if row.ID != want.ID || row.ProjectID != expected.projectID || row.TypeID != want.TypeID || row.Status != want.Status ||
			row.CanEdit != expected.canEdit || len(row.Values) != 1 ||
			string(row.Values[expected.fieldID]) != string(want.Values[expected.fieldID]) {
			h.t.Fatalf("incorrect work item or per-type projection on page %d: %+v", i+1, row)
		}
		if i == 0 {
			continuation.Cursor = page.NextCursor
		}
		input.Cursor = page.NextCursor
	}
	return continuation
}

func workItemConfigurationSortTypeQuery(input workitemquery.CrossProjectRecordQueryInput, direction string) workitemquery.CrossProjectRecordQueryInput {
	const sharedRankKey = "release-order"
	input.Sort = &workitemquery.CrossProjectRecordSort{FieldKey: sharedRankKey, FieldKind: "number", Direction: direction}
	input.Projects = slices.Clone(input.Projects)
	input.Projects[0].FieldMappings = []workitemquery.CrossProjectRecordFieldMapping{
		{FieldKey: sharedRankKey, ProjectFieldKey: "priority-engineering", TypeKey: "ticket-engineering"},
		{FieldKey: sharedRankKey, ProjectFieldKey: releasePackageRankKey, TypeKey: releasePackageTypeID},
	}
	input.Projects[1].FieldMappings = []workitemquery.CrossProjectRecordFieldMapping{
		{FieldKey: sharedRankKey, ProjectFieldKey: "priority-operations"},
	}
	return input
}

func workItemConfigurationQueryAcceptance(h configurationHTTP, adminAuth, memberAuth string, first, second definitionmodel.Project,
	local, releasePackage, remote workitembiz.WorkItemSnapshot, viewPath string, verifyTypedViews func(string, bool), adopt func()) {
	h.t.Helper()
	const queryPath = "/open/v1/records:query"
	projectScope := func(project definitionmodel.Project, namespace string) workitemquery.CrossRecordProjectQuery {
		return workitemquery.CrossRecordProjectQuery{ProjectID: project.ID, Query: workitemquery.RecordQueryInput{
			TypeIDs: []string{"ticket-" + namespace}, Search: "交付验收",
			Filter: &workitemquery.RecordQueryFilter{FieldID: "state-" + namespace, Operator: "eq", Value: json.RawMessage(`"done-` + namespace + `"`)},
		}}
	}
	query := workitemquery.CrossProjectRecordQueryInput{Projects: []workitemquery.CrossRecordProjectQuery{projectScope(first, "engineering"), projectScope(second, "operations")}, Limit: 1}
	shared := workitemquery.CrossProjectRecordQueryInput{
		Projects: []workitemquery.CrossRecordProjectQuery{{ProjectID: first.ID}, {ProjectID: second.ID}},
		Limit:    1,
		Shared: &workitemquery.CrossProjectRecordSharedCriteria{TypeKeys: []string{"ticket-engineering", "ticket-operations"}, Search: "交付验收",
			Filter: &workitemquery.PortableFilter{FieldKey: "delivery-state", FieldKind: "select", Operator: "eq", Value: json.RawMessage(`"发布就绪"`)}},
	}
	withOperationsMapping := func(input workitemquery.CrossProjectRecordQueryInput, fieldKey string) workitemquery.CrossProjectRecordQueryInput {
		input.Projects = slices.Clone(input.Projects)
		input.Projects[1].FieldMappings = []workitemquery.CrossProjectRecordFieldMapping{{
			FieldKey: "delivery-state", ProjectFieldKey: fieldKey, TypeKey: "ticket-operations",
		}}
		return input
	}
	mapped := withOperationsMapping(shared, operationsApprovalFieldKey)
	choiceMapped := workItemConfigurationChoiceQuery(h, memberAuth, first, second, false)
	workItemConfigurationChoiceQuery(h, adminAuth, first, second, true)
	readPage := func(identity string, input workitemquery.CrossProjectRecordQueryInput) workitemquery.CrossProjectRecordQueryPage {
		h.t.Helper()
		return configurationHTTPDecode[workitemquery.CrossProjectRecordQueryPage](h, http.MethodPost, queryPath, identity, input, http.StatusOK)
	}
	assertRows := func(identity string, query workitemquery.CrossProjectRecordQueryInput, canEditFirst bool) workitemquery.CrossProjectRecordQueryInput {
		h.t.Helper()
		start := readPage(identity, query)
		if len(start.Items) != 1 || len(start.ProjectRevisions) != 2 || start.NextCursor == "" {
			h.t.Fatalf("multi-project query did not return its first result and scoped revisions: %+v", start)
		}
		continued := query
		continued.Cursor = start.NextCursor
		last := readPage(identity, continued)
		if len(last.Items) != 1 || last.NextCursor != "" {
			h.t.Fatalf("multi-project continuation did not end after two eligible work items: %+v", last)
		}
		rows := map[string]workitemquery.CrossProjectRecordQueryItem{start.Items[0].ID: start.Items[0], last.Items[0].ID: last.Items[0]}
		firstRow, secondRow := rows[local.ID], rows[remote.ID]
		if firstRow.ProjectID != first.ID || secondRow.ProjectID != second.ID || firstRow.CanEdit != canEditFirst || secondRow.CanEdit ||
			string(firstRow.Values["state-engineering"]) != `"done-engineering"` || string(secondRow.Values["state-operations"]) != `"done-operations"` ||
			string(secondRow.Values[operationsApprovalFieldID]) != `"approval-ready"` ||
			string(secondRow.Values[operationsRolloutFieldID]) != `"rollout-open"` ||
			firstRow.Values["notes-engineering"] != nil || secondRow.Values["notes-operations"] != nil {
			h.t.Fatalf("incorrect multi-project authorization or project-local field projection: %+v", rows)
		}
		return continued
	}
	protectedCriteria := *shared.Shared
	protectedCriteria.Filter = &workitemquery.PortableFilter{FieldKey: "review-notes", FieldKind: "text", Operator: "is_set"}
	protected := shared
	protected.Shared = &protectedCriteria
	const reviewAlias = "review-annotation"
	mappedProtectedCriteria := *shared.Shared
	mappedProtectedCriteria.Filter = &workitemquery.PortableFilter{FieldKey: reviewAlias, FieldKind: "text", Operator: "is_set"}
	mappedProtected := shared
	mappedProtected.Shared = &mappedProtectedCriteria
	mappedProtected.Projects = slices.Clone(mappedProtected.Projects)
	for i := range mappedProtected.Projects {
		mappedProtected.Projects[i].FieldMappings = []workitemquery.CrossProjectRecordFieldMapping{{
			FieldKey: reviewAlias, ProjectFieldKey: "review-notes",
		}}
	}
	assertSharedFieldPrivacy := func(identity string) {
		h.t.Helper()
		for _, probe := range []workitemquery.CrossProjectRecordQueryInput{protected, mappedProtected} {
			if page := readPage(identity, probe); len(page.Items) != 0 || page.NextCursor != "" {
				h.t.Fatalf("shared predicate disclosed protected field presence: %+v", page)
			}
		}
	}
	memberContinuation := assertRows(memberAuth, query, true)
	memberSharedContinuation := assertRows(memberAuth, shared, true)
	memberMappedContinuation := assertRows(memberAuth, mapped, true)
	memberChoiceContinuation := assertRows(memberAuth, choiceMapped, true)
	localTypeQuery := workItemConfigurationLocalTypeQuery(h, memberAuth, first, second, local, releasePackage, remote)
	memberTypeContinuation := assertWorkItemConfigurationLocalTypePages(h, memberAuth, localTypeQuery, true, local, releasePackage, remote)
	memberTypeAsc := workItemConfigurationSortTypeQuery(localTypeQuery, "asc")
	memberTypeDesc := workItemConfigurationSortTypeQuery(localTypeQuery, "desc")
	memberSortContinuation := assertWorkItemConfigurationLocalTypePages(h, memberAuth, memberTypeAsc, true,
		local, releasePackage, remote, remote.ID, local.ID, releasePackage.ID)
	assertWorkItemConfigurationLocalTypePages(h, memberAuth, memberTypeDesc, true,
		local, releasePackage, remote, local.ID, remote.ID, releasePackage.ID)
	changedSortMapping := memberSortContinuation
	changedSortMapping.Projects = slices.Clone(changedSortMapping.Projects)
	changedSortMapping.Projects[1].FieldMappings = slices.Clone(changedSortMapping.Projects[1].FieldMappings)
	changedSortMapping.Projects[1].FieldMappings[0].ProjectFieldKey = "missing-operations-priority"
	h.expectProblem(http.MethodPost, queryPath, memberAuth, changedSortMapping, http.StatusBadRequest, "invalid_cursor")
	changedSortMapping.Cursor = ""
	assertWorkItemConfigurationLocalTypePages(h, memberAuth, changedSortMapping, true,
		local, releasePackage, remote, local.ID, remote.ID, releasePackage.ID)
	sortedAnchorPath := "/open/v1/projects/" + second.ID + "/records/" + remote.ID
	sortedAnchor := configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodGet, sortedAnchorPath, adminAuth, nil, http.StatusOK)
	updateAnchorRank := func(revision workitemmodel.WorkItemRevision, rank json.RawMessage) workitembiz.WorkItemSnapshot {
		h.t.Helper()
		return configurationHTTPDecode[workitembiz.WorkItemSnapshot](h, http.MethodPatch, sortedAnchorPath, adminAuth,
			workitembiz.UpdateWorkItemInput{Revision: revision, Values: map[string]json.RawMessage{"rank-operations": rank}}, http.StatusOK)
	}
	sortedAnchor = updateAnchorRank(sortedAnchor.Revision, json.RawMessage(`30.25`))
	h.expectProblem(http.MethodPost, queryPath, memberAuth, memberSortContinuation, http.StatusConflict, "stale_query_cursor")
	assertWorkItemConfigurationLocalTypePages(h, memberAuth, memberTypeDesc, true,
		local, releasePackage, remote, remote.ID, local.ID, releasePackage.ID)
	updateAnchorRank(sortedAnchor.Revision, json.RawMessage(`20.125`))
	memberSortContinuation = assertWorkItemConfigurationLocalTypePages(h, memberAuth, memberTypeAsc, true,
		local, releasePackage, remote, remote.ID, local.ID, releasePackage.ID)
	changedTypeQuery := memberTypeContinuation
	changedTypeQuery.Projects = slices.Clone(changedTypeQuery.Projects)
	changedTypeQuery.Projects[0].TypeQueries = slices.Clone(changedTypeQuery.Projects[0].TypeQueries)
	changedTypeQuery.Projects[0].TypeQueries[1].Query.Filter = &workitemquery.RecordQueryFilter{
		FieldID: releasePackageFieldID, Operator: "eq", Value: json.RawMessage(`"package-waiting"`),
	}
	h.expectProblem(http.MethodPost, queryPath, memberAuth, changedTypeQuery, http.StatusBadRequest, "invalid_cursor")
	assertSharedFieldPrivacy(memberAuth)
	if page := readPage(adminAuth, mappedProtected); len(page.Items) != 1 || page.NextCursor == "" {
		h.t.Fatalf("mapped protected-field query did not match for the administrator: %+v", page)
	}
	const absentApproval = "missing-release-approval"
	missingMapping := withOperationsMapping(mapped, absentApproval)
	if page := readPage(memberAuth, missingMapping); len(page.Items) != 1 || page.Items[0].ID != local.ID || page.NextCursor != "" {
		h.t.Fatalf("missing explicit mapping fell back to a common field key: %+v", page)
	}
	h.expectProblem(http.MethodPost, queryPath, memberAuth, withOperationsMapping(memberMappedContinuation, absentApproval), http.StatusBadRequest, "invalid_cursor")
	changedChoices := memberChoiceContinuation
	changedChoices.Projects = slices.Clone(changedChoices.Projects)
	changedChoices.Projects[1].FieldMappings = slices.Clone(changedChoices.Projects[1].FieldMappings)
	changedChoices.Projects[1].FieldMappings[0].OptionMappings = []workitemquery.CrossProjectRecordOptionMapping{{
		Label: workItemQueryChoiceLabel, ProjectLabel: "暂停上线",
	}}
	h.expectProblem(http.MethodPost, queryPath, memberAuth, changedChoices, http.StatusBadRequest, "invalid_cursor")
	changedChoices.Cursor, changedChoices.Limit = "", 10
	if page := readPage(memberAuth, changedChoices); len(page.Items) != 2 || !slices.ContainsFunc(page.Items, func(item workitemquery.CrossProjectRecordQueryItem) bool {
		return item.ProjectID == second.ID && item.ID != remote.ID && string(item.Values[operationsRolloutFieldID]) == `"rollout-hold"`
	}) {
		h.t.Fatalf("changing only the mapped choice did not select the other operations work item: %+v", page)
	}
	changedTypeMapping := memberChoiceContinuation
	changedTypeMapping.Projects = slices.Clone(changedTypeMapping.Projects)
	changedTypeMapping.Projects[0].TypeMappings = []workitemquery.CrossProjectRecordTypeMapping{{TypeKey: workItemQueryTypeKey, ProjectTypeKey: "feature"}}
	h.expectProblem(http.MethodPost, queryPath, memberAuth, changedTypeMapping, http.StatusBadRequest, "invalid_cursor")
	changedTypeMapping.Cursor = ""
	if page := readPage(memberAuth, changedTypeMapping); len(page.Items) != 1 || page.Items[0].ID != remote.ID || page.NextCursor != "" {
		h.t.Fatalf("changing the shared type mapping did not exclude the engineering work item: %+v", page)
	}
	firstRestriction := workitemquery.CrossRecordProjectQuery{ProjectID: first.ID, Query: workitemquery.RecordQueryInput{
		TypeIDs: []string{"ticket-engineering"},
		Filter:  &workitemquery.RecordQueryFilter{FieldID: "state-engineering", Operator: "eq", Value: json.RawMessage(`"later-engineering"`)},
	}}
	combined := configurationHTTPDecode[workitemquery.CrossProjectRecordQueryPage](h, http.MethodPost, queryPath, memberAuth, map[string]any{
		"projects": []any{firstRestriction, map[string]string{"projectId": second.ID}},
		"shared":   shared.Shared,
	}, http.StatusOK)
	if len(combined.Items) != 1 || combined.Items[0].ID != remote.ID ||
		combined.Items[0].ProjectID != second.ID || combined.NextCursor != "" {
		h.t.Fatalf("shared and optional project-local predicates were not combined: %+v", combined)
	}
	changed := memberSharedContinuation
	criteria, filter := *shared.Shared, *shared.Shared.Filter
	filter.Value = json.RawMessage(`"暂缓"`)
	criteria.Filter = &filter
	changed.Shared = &criteria
	h.expectProblem(http.MethodPost, queryPath, memberAuth, changed, http.StatusBadRequest, "invalid_cursor")
	adopt()
	h.expectProblem(http.MethodPost, queryPath, memberAuth, memberContinuation, http.StatusConflict, "stale_query_cursor")
	h.expectProblem(http.MethodPost, queryPath, memberAuth, memberSharedContinuation, http.StatusConflict, "stale_query_cursor")
	h.expectProblem(http.MethodPost, queryPath, memberAuth, memberMappedContinuation, http.StatusConflict, "stale_query_cursor")
	h.expectProblem(http.MethodPost, queryPath, memberAuth, memberChoiceContinuation, http.StatusConflict, "stale_query_cursor")
	h.expectProblem(http.MethodPost, queryPath, memberAuth, memberTypeContinuation, http.StatusConflict, "stale_query_cursor")
	h.expectProblem(http.MethodPost, queryPath, memberAuth, memberSortContinuation, http.StatusConflict, "stale_query_cursor")
	memberContinuation = assertRows(memberAuth, query, true)
	memberSharedContinuation = assertRows(memberAuth, shared, true)
	memberMappedContinuation = assertRows(memberAuth, mapped, true)
	memberChoiceContinuation = assertRows(memberAuth, choiceMapped, true)
	memberTypeContinuation = assertWorkItemConfigurationLocalTypePages(h, memberAuth, localTypeQuery, true, local, releasePackage, remote)
	memberSortContinuation = assertWorkItemConfigurationLocalTypePages(h, memberAuth, memberTypeAsc, true,
		local, releasePackage, remote, remote.ID, local.ID, releasePackage.ID)

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeProjectsRead}
	app := configurationHTTPDecode[openplatformbiz.Application](h, http.MethodPost, "/open/v1/applications", adminAuth,
		openplatformbiz.CreateApplicationInput{Name: "发布读取应用", Visibility: "private", Scopes: scopes}, http.StatusCreated)
	installation := configurationHTTPDecode[openplatformbiz.ApplicationInstallationCredential](h, http.MethodPost, "/open/v1/application-installations", adminAuth,
		openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes}, http.StatusCreated)
	grantPath := "/open/v1/application-installations/" + installation.Installation.ID + "/projects/"
	h.request(http.MethodPut, grantPath+first.ID, adminAuth, map[string]any{"role": "editor"}, http.StatusBadRequest)
	h.request(http.MethodPut, grantPath+first.ID, adminAuth, map[string]any{"role": "viewer", "automationAssign": true}, http.StatusBadRequest)
	for _, project := range []definitionmodel.Project{first, second} {
		h.request(http.MethodPut, grantPath+project.ID, adminAuth, map[string]any{"role": "viewer", "automationAssign": false}, http.StatusOK)
	}
	basicAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(installation.ClientID+":"+installation.ClientSecret))
	appAuth := func(scope string) string {
		h.t.Helper()
		token := configurationHTTPDecode[openplatformbiz.ApplicationAccessToken](h, http.MethodPost, "/oauth/token", basicAuth,
			url.Values{"grant_type": {"client_credentials"}, "scope": {scope}}, http.StatusOK)
		return "Bearer " + token.AccessToken
	}
	application := appAuth(openplatformbiz.ApplicationScopeWorkItemsRead)
	projectsOnly := appAuth(openplatformbiz.ApplicationScopeProjectsRead)
	h.expectProblem(http.MethodPost, queryPath, projectsOnly, query, http.StatusForbidden, "insufficient_scope")
	h.expectProblem(http.MethodGet, "/open/v1/projects/"+first.ID+"/record-schema", projectsOnly, nil, http.StatusForbidden, "insufficient_scope")
	h.expectProblem(http.MethodPost, queryPath, application, memberContinuation, http.StatusBadRequest, "invalid_cursor")
	h.expectProblem(http.MethodPost, queryPath, application, memberSharedContinuation, http.StatusBadRequest, "invalid_cursor")
	h.expectProblem(http.MethodPost, queryPath, application, memberMappedContinuation, http.StatusBadRequest, "invalid_cursor")
	h.expectProblem(http.MethodPost, queryPath, application, memberChoiceContinuation, http.StatusBadRequest, "invalid_cursor")
	h.expectProblem(http.MethodPost, queryPath, application, memberTypeContinuation, http.StatusBadRequest, "invalid_cursor")
	h.expectProblem(http.MethodPost, queryPath, application, memberSortContinuation, http.StatusBadRequest, "invalid_cursor")
	appContinuation := assertRows(application, query, false)
	appSharedContinuation := assertRows(application, shared, false)
	appMappedContinuation := assertRows(application, mapped, false)
	appChoiceMapped := workItemConfigurationChoiceQuery(h, application, first, second, false)
	appChoiceContinuation := assertRows(application, appChoiceMapped, false)
	appTypeQuery := workItemConfigurationLocalTypeQuery(h, application, first, second, local, releasePackage, remote)
	appTypeContinuation := assertWorkItemConfigurationLocalTypePages(h, application, appTypeQuery, false, local, releasePackage, remote)
	appTypeAsc := workItemConfigurationSortTypeQuery(appTypeQuery, "asc")
	appSortContinuation := assertWorkItemConfigurationLocalTypePages(h, application, appTypeAsc, false,
		local, releasePackage, remote, remote.ID, local.ID, releasePackage.ID)
	assertWorkItemConfigurationLocalTypePages(h, application, workItemConfigurationSortTypeQuery(appTypeQuery, "desc"), false,
		local, releasePackage, remote, local.ID, remote.ID, releasePackage.ID)
	assertSharedFieldPrivacy(application)
	appView := configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodGet, viewPath, application, nil, http.StatusOK)
	assertWorkItemConfigurationRelatedRows(h.t, appView, local.ID, remote.ID)
	appAnchor, _, _ := strings.Cut(viewPath, "/related-views/")
	linksPath := appAnchor + "/cross-space-links"
	h.expectProblem(http.MethodGet, linksPath, projectsOnly, nil, http.StatusForbidden, "insufficient_scope")
	appLinks := configurationHTTPDecode[crossspacemodel.CrossSpaceLinkPage](h, http.MethodGet, linksPath, application, nil, http.StatusOK)
	if !slices.ContainsFunc(appLinks.Items, func(link crossspacemodel.CrossSpaceRecordLink) bool { return link.TargetRecordID == remote.ID }) {
		h.t.Fatalf("installation could not read the authorized cross-space link: %+v", appLinks.Items)
	}
	verifyTypedViews(application, true)
	h.request(http.MethodDelete, grantPath+second.ID, adminAuth, nil, http.StatusNoContent)
	appLinks = configurationHTTPDecode[crossspacemodel.CrossSpaceLinkPage](h, http.MethodGet, linksPath, application, nil, http.StatusOK)
	if slices.ContainsFunc(appLinks.Items, func(link crossspacemodel.CrossSpaceRecordLink) bool { return link.TargetProjectID == second.ID }) {
		h.t.Fatalf("cross-space link stayed visible after revoking the target project grant: %+v", appLinks.Items)
	}
	h.expectProblem(http.MethodGet, "/open/v1/projects/"+second.ID+"/record-schema", application, nil, http.StatusNotFound, "project_not_found")
	for _, forbidden := range []workitemquery.CrossProjectRecordQueryInput{
		query, appContinuation, shared, appSharedContinuation, mapped, appMappedContinuation, appChoiceMapped, appChoiceContinuation,
		appTypeQuery, appTypeContinuation, appTypeAsc, appSortContinuation,
	} {
		h.expectProblem(http.MethodPost, queryPath, application, forbidden, http.StatusNotFound, "project_not_found")
	}
	for _, partialQuery := range []workitemquery.CrossProjectRecordQueryInput{query, shared, mapped, appChoiceMapped} {
		partialQuery.Projects = partialQuery.Projects[:1]
		if page := readPage(application, partialQuery); len(page.Items) != 1 || page.Items[0].ID != local.ID ||
			page.Items[0].Values["notes-engineering"] != nil || page.NextCursor != "" {
			h.t.Fatalf("revoking the second project changed the application first-project grant: %+v", page)
		}
	}
	appTypeQuery.Projects = appTypeQuery.Projects[:1]
	assertWorkItemConfigurationLocalTypePages(h, application, appTypeQuery, false, local, releasePackage, remote)
	appTypeAsc.Projects = appTypeAsc.Projects[:1]
	assertWorkItemConfigurationLocalTypePages(h, application, appTypeAsc, false,
		local, releasePackage, remote, local.ID, releasePackage.ID)
	appView = configurationHTTPDecode[workitembiz.RecordRelatedViewPage](h, http.MethodGet, viewPath, application, nil, http.StatusOK)
	assertWorkItemConfigurationRelatedRows(h.t, appView, local.ID)
	verifyTypedViews(application, false)
}

type configurationHTTP struct {
	t      *testing.T
	ctx    context.Context
	server *httptest.Server
}

func configurationHTTPDecode[T any](h configurationHTTP, method, path, auth string, input any, status int) T {
	h.t.Helper()
	var result T
	if err := json.Unmarshal(h.request(method, path, auth, input, status), &result); err != nil {
		h.t.Fatalf("decode %s %s response: %v", method, path, err)
	}
	return result
}

func (h configurationHTTP) expectProblem(method, path, auth string, input any, status int, code string) {
	h.t.Helper()
	problem := configurationHTTPDecode[struct {
		Code      string `json:"code"`
		RequestID string `json:"requestId"`
	}](h, method, path, auth, input, status)
	if problem.Code != code || problem.RequestID == "" {
		h.t.Fatalf("%s %s returned unexpected structured error: %+v, want %s", method, path, problem, code)
	}
}

func (h configurationHTTP) request(method, path, auth string, input any, status int) []byte {
	h.t.Helper()
	var body io.Reader
	var contentType string
	switch value := input.(type) {
	case nil:
	case url.Values:
		body, contentType = strings.NewReader(value.Encode()), "application/x-www-form-urlencoded"
	default:
		raw, err := json.Marshal(input)
		if err != nil {
			h.t.Fatal(err)
		}
		body, contentType = bytes.NewReader(raw), "application/json"
	}
	req, err := http.NewRequestWithContext(h.ctx, method, h.server.URL+path, body)
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Authorization", auth)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	response, err := h.server.Client().Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		h.t.Fatal(err)
	}
	if response.StatusCode != status {
		var problem struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &problem)
		h.t.Fatalf("%s %s returned %d, want %d (code=%q oauth_error=%q)", method, path, response.StatusCode, status, problem.Code, problem.Error)
	}
	return raw
}

// nativeHTTPTestDB seeds demonstration work item types. This fixture starts
// from a migrated schema so all business configuration enters over HTTP.
func workItemConfigurationHTTPDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL HTTP test")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid PostgreSQL test configuration")
	}
	admin := stdlib.OpenDB(*config)
	t.Cleanup(func() { admin.Close() })
	schema := pgx.Identifier{"ones_configuration_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	config.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { db.Close() })
	if err := platformschema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	return db
}
