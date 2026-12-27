package definition_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestReviewElementTypeReuseOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID, RequestID: "reuse-review-elements"}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "Review element reuse")
	must(t, err)
	source, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "Review source", SpaceID: space.ID})
	must(t, err)
	target, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "Review target", SpaceID: space.ID})
	must(t, err)

	definition := projectfixture.ReviewElementDefinition()
	node := &definition.Workflows[0].NodeFlow.Nodes[0]
	entry := node.PlanDeliverables.Generate[0]
	conditions := []configmodel.ProjectNodeCondition{{FieldID: "highload", Equals: json.RawMessage("true")}}
	node.PlanDeliverables.Generate[0] = configmodel.ProjectPlanDeliverableGeneration{ID: entry.ID, ElementKey: "api-check",
		Overrides: &configmodel.ProjectReviewElementOverrides{Conditions: &conditions}}
	definition.ReviewElements = []configmodel.ProjectReviewElementDefinition{{
		Key: "api-check", Title: entry.Title, TargetTypeID: entry.TargetTypeID, WorkflowID: entry.WorkflowID,
		Values: entry.Values, RequireCompletion: true, ConclusionNodeID: entry.ConclusionNodeID,
	}}
	_, err = publishProjectDefinition(ctx, repo, actor, source.ID, definition)
	must(t, err)

	localDefinition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{{ID: "local-check", Key: "local-check", Name: "Local check"}},
		ReviewElements: []configmodel.ProjectReviewElementDefinition{{
			Key: "api-check", Title: "Local API review", TargetTypeID: "local-check",
		}},
	}
	_, err = publishProjectDefinition(ctx, repo, actor, target.ID, localDefinition)
	must(t, err)

	link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceProjectID: source.ID, SourceTypeID: "requirement",
	})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if link.State != "active" || link.TargetTypeID == "" {
		t.Fatalf("review element reuse failed: %+v", link)
	}
	readTarget := func() configmodel.ProjectDefinitionDraft {
		t.Helper()
		draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID)
		must(t, err)
		return draft
	}
	draft := readTarget()
	byKey := func(key string) configmodel.ProjectReviewElementDefinition {
		t.Helper()
		for _, item := range draft.Configuration.ReviewElements {
			if item.Key == key {
				return item
			}
		}
		t.Fatalf("element %q missing from definition: %+v", key, draft.Configuration.ReviewElements)
		return configmodel.ProjectReviewElementDefinition{}
	}
	if len(draft.Configuration.ReviewElements) != 2 || byKey("api-check").Title != "Local API review" {
		t.Fatalf("reuse replaced the local library item: %+v", draft.Configuration.ReviewElements)
	}
	mappedWorkflow := slices.IndexFunc(draft.Configuration.Workflows, func(workflow configmodel.ProjectWorkflow) bool {
		return workflow.Key == "requirement-review"
	})
	mappedType := slices.IndexFunc(draft.Configuration.Types, func(kind configmodel.ProjectWorkItemType) bool {
		return kind.Key == "element"
	})
	fieldID := func(key string) string {
		t.Helper()
		i := slices.IndexFunc(draft.Configuration.Fields, func(field configmodel.ProjectField) bool { return field.Key == key })
		if i < 0 {
			t.Fatalf("missing copied field %q: %+v", key, draft.Configuration.Fields)
		}
		return draft.Configuration.Fields[i].ID
	}
	if mappedWorkflow < 0 || mappedType < 0 {
		t.Fatalf("missing copied workflow/type: %+v", draft.Configuration)
	}
	ref := draft.Configuration.Workflows[mappedWorkflow].NodeFlow.Nodes[0].PlanDeliverables.Generate[0]
	copied := byKey(ref.ElementKey)
	localType := draft.Configuration.Types[mappedType]
	if ref.ElementKey == "api-check" || copied.TargetTypeID != localType.ID || copied.WorkflowID != localType.DefaultWorkflowID ||
		string(copied.Values[fieldID("checklist")]) != string(entry.Values["checklist"]) ||
		(*ref.Overrides.Conditions)[0].FieldID != fieldID("highload") {
		t.Fatalf("references did not follow the copied components: element=%+v reference=%+v", copied, ref)
	}

	updated, err := editProjectDefinition(ctx, repo, actor, source.ID, func(source *configmodel.ProjectDefinition) {
		source.ReviewElements[0].Title = "Updated API checklist"
	})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if link.State != "active" || link.SourceRevision != updated.Revision {
		t.Fatalf("source edit did not reach the target: %+v", link)
	}
	draft = readTarget()
	if byKey(ref.ElementKey).Title != "Updated API checklist" || byKey("api-check").Title != "Local API review" {
		t.Fatalf("source edit changed the mapped identity or the local definition: %+v", draft.Configuration.ReviewElements)
	}
	for i := range draft.Configuration.ReviewElements {
		if draft.Configuration.ReviewElements[i].Key == ref.ElementKey {
			draft.Configuration.ReviewElements[i].Title = "Invalid local edit"
		}
	}
	_, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	requireWorkItemTypeReuseError(t, err, "work_item_type_reuse_read_only")

	// Secondary copies participate in the same lineage checks as the primary type.
	_, err = repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), source.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceProjectID: target.ID, SourceTypeID: copied.TargetTypeID,
	})
	requireWorkItemTypeReuseError(t, err, "work_item_type_reuse_cycle")

	otherLink, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceProjectID: source.ID, SourceTypeID: entry.TargetTypeID,
	})
	must(t, err)
	otherLink = runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, otherLink.ID)
	if otherLink.State != "active" || otherLink.TargetTypeID == "" || otherLink.TargetTypeID == copied.TargetTypeID {
		t.Fatalf("independent link did not get a separate type copy: %+v", otherLink)
	}
	draft = readTarget()
	if byKey(ref.ElementKey).TargetTypeID != copied.TargetTypeID {
		t.Fatalf("independent link replaced the source type's dependency: %+v", draft.Configuration.ReviewElements)
	}

	// An unrelated cross-type dependency still requires the ordinary mapping flow.
	_, err = editProjectDefinition(ctx, repo, actor, source.ID, func(source *configmodel.ProjectDefinition) {
		source.Types = append(source.Types, configmodel.ProjectWorkItemType{
			ID: "ordinary-output", Key: "ordinary-output", Name: "Ordinary output",
		})
		plan := source.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables
		plan.Generate = append(plan.Generate, configmodel.ProjectPlanDeliverableGeneration{
			ID: "ordinary-output", TargetTypeID: "ordinary-output", Title: "Ordinary output",
		})
	})
	must(t, err)
	_, err = repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceProjectID: source.ID, SourceTypeID: "requirement",
	})
	requireWorkItemTypeReuseError(t, err, "work_item_type_reuse_requires_type_mapping")
}

func TestReviewElementTypeReuseRetainsGeneratedRecordsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "Review element reuse history")
	must(t, err)
	source, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "Review configuration", SpaceID: space.ID})
	must(t, err)
	target, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "Review operations", SpaceID: space.ID})
	must(t, err)

	definition := projectfixture.ReviewElementDefinition()
	definition.ReviewElements = []configmodel.ProjectReviewElementDefinition{{
		Key: "api-design", TargetTypeID: "element", WorkflowID: "element-flow", Title: "API design",
		RequireCompletion: true, ConclusionNodeID: "decide", Values: map[string]json.RawMessage{"checklist": json.RawMessage(`"Original checklist"`)},
	}}
	definition.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate = []configmodel.ProjectPlanDeliverableGeneration{
		{ID: "api-slot", ElementKey: "api-design"},
	}
	_, err = publishProjectDefinition(ctx, repo, actor, source.ID, definition)
	must(t, err)
	link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceProjectID: source.ID, SourceTypeID: "requirement",
	})
	must(t, err)
	sync := func() configmodel.WorkItemTypeReuse {
		t.Helper()
		next := runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
		if next.State != "active" || next.TargetTypeID == "" {
			t.Fatalf("review element sync failed: %+v", next)
		}
		return next
	}
	link = sync()
	readDefinition := func() configmodel.ProjectDefinition {
		t.Helper()
		draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID)
		must(t, err)
		return draft.Configuration
	}
	local := readDefinition()
	targetTypeID := local.ReviewElements[0].TargetTypeID
	checklistID := ""
	pmID := ""
	for _, field := range local.Fields {
		if field.Key == "checklist" {
			checklistID = field.ID
		}
	}
	for _, role := range local.Roles {
		if role.Key == "pm" {
			pmID = role.ID
		}
	}
	create := func(title string) workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), target.ID, workitemmodel.CreateWorkItemInput{
			TypeID: link.TargetTypeID, Title: title,
			RoleAssignments: map[string][]string{pmID: {actor.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	elements := func(recordID string) []planningmodel.RecordPlanGeneratedDeliverable {
		t.Helper()
		plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), target.ID, recordID)
		must(t, err)
		for _, row := range plan.Rows {
			if row.Kind == "node" && row.NodeID == "review" {
				return row.GeneratedDeliverables
			}
		}
		t.Fatalf("review node missing for %s", recordID)
		return nil
	}
	original := create("Needs review")
	generated := elements(original.ID)
	if len(generated) != 1 || generated[0].TypeID != targetTypeID {
		t.Fatalf("expected original generated review element: %+v", generated)
	}

	removed, err := editProjectDefinition(ctx, repo, actor, source.ID, func(source *configmodel.ProjectDefinition) {
		source.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = nil
		source.ReviewElements = nil
	})
	must(t, err)
	link = sync()
	if link.SourceRevision != removed.Revision || len(readDefinition().ReviewElements) != 0 {
		t.Fatalf("removed library entry did not synchronize: %+v", link)
	}
	originalElement, err := repo.WorkItems.Record(ctx, workItemActor(actor), target.ID, generated[0].RecordID)
	must(t, err)
	if originalElement.TypeID != targetTypeID || originalElement.Title != "API design" ||
		string(originalElement.Values[checklistID]) != `"Original checklist"` {
		t.Fatalf("original work item lost its retired definition: %+v", originalElement)
	}
	if retained := elements(original.ID); len(retained) != 1 || retained[0].RecordID != originalElement.ID {
		t.Fatalf("original generated link disappeared: %+v", retained)
	}
	withoutElement := create("Uses new workflow")
	if len(elements(withoutElement.ID)) != 0 {
		t.Fatal("updated workflow still generates the retired review element")
	}

	_, err = editProjectDefinition(ctx, repo, actor, target.ID, func(target *configmodel.ProjectDefinition) {
		for i := range target.Types {
			if target.Types[i].ID == targetTypeID {
				target.Types[i].Name = "Locally maintained review element"
			}
		}
	})
	must(t, err)
	reintroduced, err := publishProjectDefinition(ctx, repo, actor, source.ID, definition)
	must(t, err)
	link = sync()
	local = readDefinition()
	if link.SourceRevision != reintroduced.Revision || len(local.ReviewElements) != 1 ||
		local.ReviewElements[0].TargetTypeID == targetTypeID {
		t.Fatalf("reintroduced element reclaimed the retired type: %+v", local.ReviewElements)
	}
	if !slices.ContainsFunc(local.Types, func(kind configmodel.ProjectWorkItemType) bool {
		return kind.ID == targetTypeID && kind.Name == "Locally maintained review element"
	}) {
		t.Fatalf("reintroduced element replaced local edits on the retired type: %+v", local.Types)
	}
	reintroducedRecord := create("Uses reintroduced library")
	newElements := elements(reintroducedRecord.ID)
	if len(newElements) != 1 || newElements[0].TypeID != local.ReviewElements[0].TargetTypeID {
		t.Fatalf("reintroduced workflow did not generate against the new type copy: %+v", newElements)
	}
}

func TestReviewElementTypeReuseRetainsElementReferencedByLocalWorkflowOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForTest(actor), "Review element local references")
	must(t, err)
	source, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "Shared review", SpaceID: space.ID})
	must(t, err)
	target, err := repo.Definition.CreateProject(ctx, definitionActorForTest(actor), configmodel.CreateProjectInput{Name: "Review with local workflow", SpaceID: space.ID})
	must(t, err)

	definition := projectfixture.ReviewElementDefinition()
	definition.ReviewElements = []configmodel.ProjectReviewElementDefinition{
		{Key: "first", TargetTypeID: "element", WorkflowID: "element-flow", Title: "First review"},
		{Key: "second", TargetTypeID: "element", WorkflowID: "element-flow", Title: "Second review"},
	}
	definition.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables.Generate = []configmodel.ProjectPlanDeliverableGeneration{
		{ID: "first-slot", ElementKey: "first"}, {ID: "second-slot", ElementKey: "second"},
	}
	_, err = publishProjectDefinition(ctx, repo, actor, source.ID, definition)
	must(t, err)
	link, err := repo.Definition.CreateWorkItemTypeReuse(ctx, definitionActorForTest(actor), target.ID, configmodel.CreateWorkItemTypeReuseInput{
		SourceProjectID: source.ID, SourceTypeID: "requirement",
	})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if link.State != "active" || link.TargetTypeID == "" {
		t.Fatalf("initial sync failed: %+v", link)
	}
	draft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID)
	must(t, err)
	var first, second configmodel.ProjectReviewElementDefinition
	for _, element := range draft.Configuration.ReviewElements {
		switch element.Title {
		case "First review":
			first = element
		case "Second review":
			second = element
		}
	}
	if first.Key == "" || second.Key == "" || first.TargetTypeID != second.TargetTypeID {
		t.Fatalf("expected two copied elements sharing a target type: %+v", draft.Configuration.ReviewElements)
	}

	var pmID string
	for _, role := range draft.Configuration.Roles {
		if role.Key == "pm" {
			pmID = role.ID
		}
	}
	if pmID == "" {
		t.Fatal("missing mapped reviewer role")
	}
	_, err = editProjectDefinition(ctx, repo, actor, target.ID, func(target *configmodel.ProjectDefinition) {
		const localFlowID = "local-review"
		flow := definition.Workflows[0]
		flow.ID, flow.Key, flow.Name = localFlowID, localFlowID, "Local review"
		nodeFlow := *flow.NodeFlow
		node := nodeFlow.Nodes[0]
		node.RoleIDs = []string{pmID}
		node.PlanDeliverables = &configmodel.ProjectPlanDeliverables{Generate: []configmodel.ProjectPlanDeliverableGeneration{
			{ID: "local-slot", ElementKey: first.Key},
		}}
		nodeFlow.Nodes = []configmodel.ProjectWorkflowNode{node}
		flow.NodeFlow = &nodeFlow
		target.Workflows = append(target.Workflows, flow)
		target.Types = append(target.Types, configmodel.ProjectWorkItemType{
			ID: "local-check", Key: "local-check", Name: "Local check", RoleIDs: []string{pmID},
			WorkflowIDs: []string{localFlowID}, DefaultWorkflowID: localFlowID,
		})
	})
	must(t, err)

	removed, err := editProjectDefinition(ctx, repo, actor, source.ID, func(source *configmodel.ProjectDefinition) {
		source.ReviewElements = source.ReviewElements[1:]
		plan := source.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables
		plan.Generate = plan.Generate[1:]
	})
	must(t, err)
	link = runWorkItemTypeReuse(t, ctx, db, repo, actor, target.ID, link.ID)
	if link.State != "active" || link.SourceRevision != removed.Revision {
		t.Fatalf("local reference prevented synchronization: %+v", link)
	}
	draft, err = repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForTest(actor), target.ID)
	must(t, err)
	if !slices.ContainsFunc(draft.Configuration.ReviewElements, func(element configmodel.ProjectReviewElementDefinition) bool {
		return element.Key == second.Key && element.TargetTypeID == second.TargetTypeID
	}) {
		t.Fatalf("the remaining synchronized element lost its type: %+v", draft.Configuration.ReviewElements)
	}
	_, err = editProjectDefinition(ctx, repo, actor, target.ID, func(target *configmodel.ProjectDefinition) {
		for i := range target.ReviewElements {
			if target.ReviewElements[i].Key == first.Key {
				target.ReviewElements[i].Title = "Locally maintained first review"
			}
		}
	})
	must(t, err)
	record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(actor), target.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "local-check", Title: "Local work item", RoleAssignments: map[string][]string{pmID: {actor.MemberID}},
	}, "")
	must(t, err)
	plan, err := repo.Planning.RecordPlan(ctx, planningActor(actor), target.ID, record.ID)
	must(t, err)
	for _, row := range plan.Rows {
		if row.Kind == "node" && row.NodeID == "review" && len(row.GeneratedDeliverables) == 1 &&
			row.GeneratedDeliverables[0].Title == "Locally maintained first review" {
			return
		}
	}
	t.Fatalf("local workflow lost its formerly shared review element: %+v", plan.Rows)
}
