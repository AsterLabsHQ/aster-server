package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestSpaceNodeResourcesOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	source, err := repo.CreateSpace(ctx, owner, "审核资源库")
	must(t, err)
	target, err := repo.CreateSpace(ctx, owner, "同步审核资源")
	must(t, err)
	_, err = repo.SetSpaceMember(ctx, owner, source.ID, editor.MemberID, "member")
	must(t, err)

	template, err := repo.CreateTemplate(ctx, owner, store.CreateTemplateInput{
		Name: "审核流程资源模板", SpaceID: source.ID, DraftOnly: true, IndependentDefinitions: true,
	})
	must(t, err)
	definition := recordFlowTestConfiguration()
	definition.Workflows[0] = resourceNodeWorkflow("ordinary", "first-review", "常规审核")
	definition.Workflows[1] = resourceNodeWorkflow("hotfix", "escalated-review", "紧急审核")
	rule := store.SpaceNodeScheduleRule{
		SourceNodeID: "first-review", TargetNodeID: "finish-review", SourceDate: "finish", TargetDate: "start", OffsetWorkdays: 2,
	}
	ordinary := definition.Workflows[0].NodeFlow
	ordinary.Nodes = append(ordinary.Nodes, store.SpaceWorkflowNode{
		ID: rule.TargetNodeID, Name: "归档审核", Completion: "any", RoleIDs: []string{"developer"},
	})
	ordinary.Edges = append(ordinary.Edges, store.SpaceNodeEdge{From: rule.SourceNodeID, To: rule.TargetNodeID})
	ordinary.ScheduleRules = []store.SpaceNodeScheduleRule{rule}
	definition.NodeResources = []store.SpaceNodeResource{{ID: "review", Key: "review", Name: "共享审核节点", Completion: "all", RoleIDs: []string{"qa"}, FormID: "qa-form"}}
	invalidResourceDuration, invalidNodeDuration := 0, 367
	definition.NodeResources[0].BaseDurationWorkdays = &invalidResourceDuration
	_, err = repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, SpaceConfiguration: &definition,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_space_node_base_duration")
	firstDuration, secondDuration := 3, 5
	definition.NodeResources[0].BaseDurationWorkdays = &firstDuration
	standalone := &definition.Workflows[1].NodeFlow.Nodes[0]
	standalone.ResourceID, standalone.BaseDurationWorkdays = "", &invalidNodeDuration
	_, err = repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, SpaceConfiguration: &definition,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_space_node_base_duration")
	standalone.ResourceID, standalone.BaseDurationWorkdays = "review", nil
	save := func(revision int64) store.ProjectTemplateDraft {
		t.Helper()
		draft, err := repo.SaveTemplateDraft(ctx, owner, template.ID, store.SaveProjectTemplateDraftInput{
			DraftRevision: revision, Name: template.Name, SpaceConfiguration: &definition,
		})
		must(t, err)
		return draft
	}
	publish := func(draft store.ProjectTemplateDraft) store.ProjectTemplateRelease {
		t.Helper()
		release, err := repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
		must(t, err)
		return release
	}
	assertNode := func(config store.SpaceConfiguration, workflowID, name, sharedID, completion, roleID, formID string, duration int) {
		t.Helper()
		for _, workflow := range config.Workflows {
			if workflow.ID != workflowID {
				continue
			}
			node := workflow.NodeFlow.Nodes[0]
			if node.Name != name || node.ResourceID != sharedID || node.Completion != completion || node.FormID != formID ||
				!slices.Equal(node.RoleIDs, []string{roleID}) || node.BaseDurationWorkdays == nil || *node.BaseDurationWorkdays != duration {
				t.Fatalf("unexpected linked node after edit/projection: %+v", node)
			}
			return
		}
		t.Fatalf("workflow %q was omitted", workflowID)
	}
	assertOrdinaryRule := func(config store.SpaceConfiguration, expected store.SpaceNodeScheduleRule) {
		t.Helper()
		for _, workflow := range config.Workflows {
			if workflow.ID == "ordinary" && slices.Equal(workflow.NodeFlow.ScheduleRules, []store.SpaceNodeScheduleRule{expected}) {
				return
			}
		}
		t.Fatalf("ordinary workflow did not keep its local date rule %+v: %+v", expected, config.Workflows)
	}

	definition.NodeResources[0].RoleIDs = []string{"undefined-role"}
	draft := save(1)
	preview, err := repo.ValidateTemplateDraftPublication(ctx, owner, template.ID, draft.DraftRevision)
	must(t, err)
	if preview.CanPublish || !slices.ContainsFunc(preview.Issues, func(issue store.TemplatePublicationIssue) bool {
		return issue.Code == "invalid_space_node_resource" && issue.Location != nil &&
			issue.Location.Section == "nodeResources" && issue.Location.ID == "review"
	}) {
		t.Fatalf("publication did not locate an invalid resource: %+v", preview.Issues)
	}

	definition.NodeResources[0].RoleIDs = []string{"qa"}
	draft = save(draft.DraftRevision)
	assertNode(*draft.SpaceConfiguration, "ordinary", "常规审核", "review", "all", "qa", "qa-form", firstDuration)
	assertNode(*draft.SpaceConfiguration, "hotfix", "紧急审核", "review", "all", "qa", "qa-form", firstDuration)
	first := publish(draft)
	limited, err := repo.TemplateRelease(ctx, editor, template.ID, first.Revision)
	must(t, err)
	if len(limited.SpaceConfiguration.NodeResources) != 0 {
		t.Fatalf("space member received the authoring library: %+v", limited.SpaceConfiguration.NodeResources)
	}
	assertNode(*limited.SpaceConfiguration, "ordinary", "常规审核", "", "all", "qa", "qa-form", firstDuration)

	project, err := repo.CreateProject(ctx, owner, store.CreateProjectInput{
		Name: "采用首个审核模板", SpaceID: source.ID, TemplateID: template.ID, TemplateRevision: first.Revision,
	})
	must(t, err)
	initial, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{Title: "旧流程实例", TypeID: "issue"}, "")
	must(t, err)

	importInput := store.SpaceTemplateImportInput{
		SourceTemplateID: template.ID, SourceTemplateRevision: first.Revision, ExpectedDraftRevision: 1, FollowSource: true,
		Selections: []store.SpaceDefinitionRef{{Kind: "nodeResource", ID: "review"}, {Kind: "workflow", ID: "ordinary"}, {Kind: "workflow", ID: "hotfix"}},
		Renames: []store.SpaceTemplateImportRename{{
			SpaceDefinitionRef: store.SpaceDefinitionRef{Kind: "nodeResource", ID: "review"},
			TargetKey:          "review-copy", TargetName: "改名的共享审核",
		}},
	}
	importPreview, err := repo.PreviewSpaceTemplateImport(ctx, owner, target.ID, importInput)
	must(t, err)
	if !importPreview.CanImport || !slices.ContainsFunc(importPreview.Items, func(item store.SpaceTemplateImportItem) bool {
		return item.Kind == "form" && item.ID == "qa-form" && !item.Selected && item.Action == "add"
	}) {
		t.Fatalf("node resource import lost its form dependency: %+v", importPreview)
	}
	imported, err := repo.ImportSpaceTemplate(ctx, owner, target.ID, importInput, importPreview.PreviewHash)
	must(t, err)
	mappedID := imported.NodeResources[0].ID
	if mappedID == "review" || imported.NodeResources[0].Key != "review-copy" ||
		imported.NodeResources[0].BaseDurationWorkdays == nil || *imported.NodeResources[0].BaseDurationWorkdays != firstDuration {
		t.Fatalf("resource rename was not applied: %+v", imported.NodeResources)
	}
	assertNode(imported, "ordinary", "常规审核", mappedID, "all", "qa", "qa-form", firstDuration)
	assertOrdinaryRule(imported, rule)
	links, err := repo.SpaceTemplateSyncLinks(ctx, owner, target.ID)
	must(t, err)
	if len(links) != 1 {
		t.Fatalf("resource import did not acquire sync claims: %+v", links)
	}

	definition = *draft.SpaceConfiguration
	definition.NodeResources[0].Completion = "any"
	definition.NodeResources[0].RoleIDs = []string{"developer"}
	definition.NodeResources[0].FormID = ""
	definition.NodeResources[0].BaseDurationWorkdays = &secondDuration
	definition.Workflows[1].NodeFlow.Nodes[0].ResourceID = ""
	nextRule := rule
	nextRule.OffsetWorkdays++
	definition.Workflows[0].NodeFlow.ScheduleRules = []store.SpaceNodeScheduleRule{nextRule}
	nextDraft := save(draft.DraftRevision)
	assertNode(*nextDraft.SpaceConfiguration, "ordinary", "常规审核", "review", "any", "developer", "", secondDuration)
	assertNode(*nextDraft.SpaceConfiguration, "hotfix", "紧急审核", "", "all", "qa", "qa-form", firstDuration)
	second := publish(nextDraft)
	synchronized, err := repo.RunNextSpaceTemplateSync(ctx)
	must(t, err)
	if !synchronized {
		t.Fatal("next release did not schedule the node resource synchronization")
	}
	synced, err := repo.SpaceDraft(ctx, owner, target.ID)
	must(t, err)
	assertNode(synced, "ordinary", "常规审核", mappedID, "any", "developer", "", secondDuration)
	assertNode(synced, "hotfix", "紧急审核", "", "all", "qa", "qa-form", firstDuration)
	assertOrdinaryRule(synced, nextRule)

	current, err := repo.Config(ctx, owner, project.ID)
	must(t, err)
	upgrade := store.ProjectTemplateUpgradeInput{TemplateRevision: second.Revision, ExpectedRevision: current.Revision, Sections: []string{"spaceConfiguration"}}
	upgradePreview, err := repo.PreviewProjectTemplateUpgrade(ctx, owner, project.ID, upgrade)
	must(t, err)
	if !upgradePreview.CanApply {
		t.Fatalf("linked-node update could not be adopted: %+v", upgradePreview)
	}
	_, err = repo.ApplyProjectTemplateUpgrade(ctx, owner, project.ID, upgrade, upgradePreview.PreviewHash)
	must(t, err)
	created, err := repo.CreateRecord(ctx, owner, project.ID, store.CreateRecordInput{Title: "新流程实例", TypeID: "issue"}, "")
	must(t, err)
	for _, tc := range []struct {
		id, role, completion string
		duration             int
	}{{initial.ID, "qa", "all", firstDuration}, {created.ID, "developer", "any", secondDuration}} {
		instance, err := repo.RecordNodeFlow(ctx, owner, project.ID, tc.id)
		must(t, err)
		node := instance.NodeFlow.Nodes[0]
		if node.ResourceID != "" || !slices.Equal(node.RoleIDs, []string{tc.role}) || node.Completion != tc.completion ||
			node.BaseDurationWorkdays == nil || *node.BaseDurationWorkdays != tc.duration {
			t.Fatalf("workflow instance did not pin its runtime configuration: %+v", node)
		}
	}

	definition = *nextDraft.SpaceConfiguration
	definition.NodeResources = nil
	draft = save(nextDraft.DraftRevision)
	_, err = repo.PublishTemplateDraft(ctx, owner, template.ID, draft.DraftRevision)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_space_node_resource_binding")
}

func resourceNodeWorkflow(workflowID, nodeID, name string) store.SpaceWorkflow {
	return store.SpaceWorkflow{ID: workflowID, Key: workflowID, Name: name, InitialStatusID: "todo",
		Statuses: []store.WorkflowStatus{
			{ID: "todo", Name: "待审核", Category: "todo"}, {ID: "active", Name: "审核中", Category: "in_progress"},
			{ID: "closed", Name: "已审核", Category: "done"},
		}, NodeFlow: &store.SpaceNodeFlow{
			StartNodeID: nodeID, InProgressStatusID: "active", CompletedStatusID: "closed",
			Nodes: []store.SpaceWorkflowNode{{ID: nodeID, ResourceID: "review", Name: name, Completion: "any", RoleIDs: []string{"developer"}}},
		}}
}
