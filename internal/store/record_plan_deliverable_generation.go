package store

import (
	"context"
	"maps"

	"ones.local/backend/internal/workitemkit"
)

const maxGeneratedPlanDeliverables = 200

type recordCreation struct {
	Record
	isTask            bool
	configRevision    int64
	flow              *recordFlowSnapshot
	taskDeliverables  *ProjectPlanDeliverables
	deliverableBudget *int
}

type planDeliverableBinding struct {
	nodeID string
	ProjectPlanDeliverableGeneration
}

func (creation recordCreation) planDeliverableBindings() []planDeliverableBinding {
	var bindings []planDeliverableBinding
	// Conditions read the source values when deliverables are generated: on creation, or when a
	// workflow upgrade starts a new epoch. Later edits never add or remove generated deliverables.
	if creation.taskDeliverables != nil {
		for _, definition := range creation.taskDeliverables.Generate {
			if planDeliverableGenerationAppliesTo(definition, creation.Values) {
				bindings = append(bindings, planDeliverableBinding{ProjectPlanDeliverableGeneration: definition})
			}
		}
	}
	if creation.flow != nil && creation.flow.NodeFlow != nil {
		for _, node := range creation.flow.NodeFlow.Nodes {
			if node.PlanDeliverables == nil {
				continue
			}
			for _, definition := range node.PlanDeliverables.Generate {
				if planDeliverableGenerationAppliesTo(definition, creation.Values) {
					bindings = append(bindings, planDeliverableBinding{nodeID: node.ID, ProjectPlanDeliverableGeneration: definition})
				}
			}
		}
	}
	return bindings
}

func generateRecordPlanDeliverables(ctx context.Context, access recordAccess, source recordCreation) error {
	return generateRecordPlanDeliverablesAtEpoch(ctx, access, source, 0)
}

func generateRecordPlanDeliverablesAtEpoch(ctx context.Context, access recordAccess, source recordCreation, epoch int64) error {
	bindings := source.planDeliverableBindings()
	if len(bindings) == 0 {
		return nil
	}
	remaining := source.deliverableBudget
	if remaining == nil {
		budget := maxGeneratedPlanDeliverables
		remaining = &budget
	}
	created, err := queryRows(ctx, access.tx, func(row scanner) ([2]string, error) {
		var binding [2]string
		err := row.Scan(&binding[0], &binding[1])
		return binding, err
	}, `SELECT source_node_id,binding_id FROM record_plan_generated_deliverables
		WHERE (tenant_id,project_id,source_id,source_workflow_epoch)=($1,$2,$3,$4)`, access.actor.TenantID, access.projectID, source.ID, epoch)
	if err != nil {
		return err
	}
	existing := make(map[[2]string]bool, len(created))
	for _, item := range created {
		existing[item] = true
	}
	for _, binding := range bindings {
		key := [2]string{binding.nodeID, binding.ID}
		if existing[key] {
			continue
		}
		if _, err := createRecordPlanDeliverable(ctx, access, source, epoch, binding, remaining); err != nil {
			return err
		}
		existing[key] = true
	}
	return nil
}

func (binding planDeliverableBinding) recordInput(remaining *int) (CreateRecordInput, error) {
	if *remaining == 0 {
		return CreateRecordInput{}, conflict("plan_deliverable_generation_limit", "此次创建关联的交付物过多，请调整工作项配置")
	}
	*remaining -= 1
	title, err := normalizeTitle(binding.Title)
	if err != nil {
		return CreateRecordInput{}, err
	}
	return CreateRecordInput{TypeID: binding.TargetTypeID, WorkflowID: binding.WorkflowID, Title: title,
		Values: maps.Clone(binding.Values)}, nil
}

func createRecordPlanDeliverable(ctx context.Context, access recordAccess, source recordCreation, epoch int64,
	binding planDeliverableBinding, remaining *int) (Record, error) {
	// The source creator also needs the ordinary authority to create the deliverable.
	input, err := binding.recordInput(remaining)
	if err != nil {
		return Record{}, err
	}
	pipeline, err := recordPipelineFrom(ctx)
	if err != nil {
		return Record{}, err
	}
	accessCtx, err := workItemAccessFromRecordAccess(access)
	if err != nil {
		return Record{}, err
	}
	tx, actor, projectID := access.tx, access.actor, access.projectID
	staged, err := pipeline.StageRecordCreationTx(ctx, tx, workitemkit.CreateRecordTxRequest{
		Access:         accessCtx,
		ConfigRevision: source.configRevision,
		Input:          workItemCreateInputFrom(input),
	}, true)
	if err != nil {
		return Record{}, err
	}
	if staged.IsTask {
		return Record{}, invalidGeneratedTaskDeliverable()
	}
	workflowID := ""
	if binding.nodeID != "" {
		workflowID = source.WorkflowID
	}
	var conclusionWorkflowID string
	var conclusionFlowConfigRevision int64
	if binding.ConclusionNodeID != "" {
		conclusionWorkflowID, conclusionFlowConfigRevision = staged.Record.WorkflowID, staged.ConfigRevision
	}
	// A newly created child has no migration receipt, so its workflow epoch is zero.
	if _, err := tx.ExecContext(ctx, `INSERT INTO record_plan_generated_deliverables
		(tenant_id,project_id,source_id,source_node_id,source_workflow_id,source_workflow_epoch,binding_id,
		 source_config_revision,deliverable_id,requires_completion,conclusion_node_id,conclusion_workflow_id,
		 conclusion_flow_config_revision,conclusion_workflow_epoch,element_key,trimmable,require_conclusion)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,0,$14,$15,$16)`, actor.TenantID, projectID, source.ID, binding.nodeID, workflowID, epoch,
		binding.ID, source.configRevision, staged.Record.ID, binding.RequireCompletion, binding.ConclusionNodeID,
		conclusionWorkflowID, conclusionFlowConfigRevision, binding.ElementKey, binding.Trimmable, binding.RequireConclusion); err != nil {
		return Record{}, err
	}
	staged.DeliverableBudget = remaining
	if err := pipeline.FinishRecordCreationTx(ctx, tx, accessCtx, staged, true); err != nil {
		return Record{}, err
	}
	return storeRecordFromWorkItem(staged.Record), nil
}

func validateAutomationPlanDeliverables(ctx context.Context, access recordAccess, source recordCreation, remaining *int) error {
	return validatePlanDeliverableGeneration(ctx, access, source, remaining, true)
}

func validatePlanDeliverableGeneration(ctx context.Context, access recordAccess, source recordCreation, remaining *int, automation bool) error {
	bindings := source.planDeliverableBindings()
	if len(bindings) == 0 {
		return nil
	}
	pipeline, err := recordPipelineFrom(ctx)
	if err != nil {
		return err
	}
	accessCtx, err := workItemAccessFromRecordAccess(access)
	if err != nil {
		return err
	}
	for _, binding := range bindings {
		input, err := binding.recordInput(remaining)
		if err != nil {
			return err
		}
		prepared, err := pipeline.PrepareRecordCreationTx(ctx, access.tx, workitemkit.CreateRecordTxRequest{
			Access:         accessCtx,
			ConfigRevision: source.configRevision,
			Input:          workItemCreateInputFrom(input),
		}, false)
		if err != nil {
			return err
		}
		if prepared.IsTask {
			return invalidGeneratedTaskDeliverable()
		}
		createdRecord := storeRecordFromWorkItem(prepared.Record)
		if automation {
			if err := access.checkAutomationRecordAudience(ctx, createdRecord); err != nil {
				return err
			}
		}
		if binding.nodeID == "" && binding.RequireCompletion && statusCategory(source.Workflow, source.Status) == "done" &&
			statusCategory(createdRecord.Workflow, createdRecord.Status) != "done" {
			return planDeliverableIncomplete()
		}
		var childFlow *recordFlowSnapshot
		if prepared.NodeFlow != nil {
			childFlow = &recordFlowSnapshot{NodeFlow: prepared.NodeFlow}
		}
		childSource := recordCreation{
			Record:           createdRecord,
			isTask:           prepared.IsTask,
			configRevision:   prepared.ConfigRevision,
			flow:             childFlow,
			taskDeliverables: prepared.TaskDeliverables,
		}
		if err := validatePlanDeliverableGeneration(ctx, access, childSource, remaining, automation); err != nil {
			return err
		}
	}
	return nil
}

func invalidGeneratedTaskDeliverable() error {
	return invalid("invalid_project_plan_deliverable_generation", "自动生成的交付物须使用普通工作项类型")
}
