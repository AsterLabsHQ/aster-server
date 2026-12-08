package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"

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

func missingReviewElementKey() error {
	return missing("review_element_not_found", "当前工作流版本中没有可用的共享评审要素")
}

func prepareAddReviewElementDeliverable(ctx context.Context, access recordAccess, source Record, flowConfigRevision, workflowEpoch int64,
	node ProjectWorkflowNode, elementKey string,
) (func(context.Context) (string, error), error) {
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	definition, err := loadProjectDefinition(ctx, tx, tenantID, projectID, flowConfigRevision)
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(definition.ReviewElements, func(item ProjectReviewElementDefinition) bool { return item.Key == elementKey })
	if index < 0 {
		return nil, missingReviewElementKey()
	}
	entry := definition.ReviewElements[index].Generation("")
	if plan := node.PlanDeliverables; plan != nil {
		index := slices.IndexFunc(plan.Generate, func(item ProjectPlanDeliverableGeneration) bool { return item.ElementKey == elementKey })
		if index >= 0 {
			entry = plan.Generate[index]
		}
	}
	kind, err := configuredProjectType(definition, source.TypeID)
	if err != nil {
		return nil, err
	}
	if err := checkPlanDeliverableGenerationConditions(definition, kind, entry); err != nil {
		return nil, err
	}
	if !planDeliverableGenerationAppliesTo(entry, source.Values) {
		return nil, conflict("review_element_condition_unmet", "此工作项不满足评审要素的生成条件")
	}
	return func(ctx context.Context) (string, error) {
		if entry.ID == "" {
			var err error
			entry.ID, err = newSystemID()
			if err != nil {
				return "", err
			}
		}
		creation := recordCreation{Record: source, configRevision: flowConfigRevision}
		budget := maxGeneratedPlanDeliverables
		child, err := createRecordPlanDeliverable(ctx, access, creation, workflowEpoch,
			planDeliverableBinding{nodeID: node.ID, ProjectPlanDeliverableGeneration: entry}, &budget)
		return child.ID, err
	}, nil
}

// Recovery keeps an old trim receipt when the source node is no longer in
// that active round. In that case the recovered record has no live binding.
func (access recordAccess) recoverTrimmedRecordReviewElement(ctx context.Context, deliverableID string) error {
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	var sourceID string
	err := tx.QueryRowContext(ctx, `WITH candidate AS (
		SELECT g.source_id,r.deleted_at IS NULL AND r.archived_at IS NULL
			AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
				=(r.flow_config_revision,r.flow_key,`+workitemkit.RecordWorkflowEpochForRecordSQL+`)
			AND COALESCE(attempt.snapshot->>'state'='active',false) AS rebind
		FROM record_plan_generated_deliverables g
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(g.tenant_id,g.project_id,g.source_id)
		LEFT JOIN record_node_attempts attempt
			ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id,attempt.attempt)
				=(g.tenant_id,g.project_id,g.source_id,g.source_node_id,g.trimmed_node_attempt)
		WHERE (g.tenant_id,g.project_id,g.deliverable_id)=($1,$2,$3) AND g.binding_state='trimmed'
	)
	UPDATE record_plan_generated_deliverables g
	SET binding_state=CASE WHEN candidate.rebind THEN 'attached' ELSE 'detached' END,
		trimmed_node_attempt=CASE WHEN candidate.rebind THEN NULL ELSE g.trimmed_node_attempt END
	FROM candidate WHERE (g.tenant_id,g.project_id,g.deliverable_id)=($1,$2,$3)
	RETURNING CASE WHEN candidate.rebind THEN candidate.source_id::text ELSE '' END`,
		tenantID, projectID, deliverableID).Scan(&sourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || sourceID == "" {
		return err
	}
	recordWriter, err := recordCommandWriterFrom(ctx)
	if err != nil {
		return err
	}
	if err := recordWriter.TouchRecordRevisionTx(ctx, tx, tenantID, projectID, sourceID); err != nil {
		return err
	}
	pipeline, err := recordPipelineFrom(ctx)
	if err != nil {
		return err
	}
	actor, err := workItemActorFromPrincipal(access.actor)
	if err != nil {
		return err
	}
	_, err = pipeline.ReconcileDeliverableAutomaticNodesTx(ctx, tx, actor, projectID, sourceID, deliverableID)
	return err
}
