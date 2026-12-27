package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const maxGeneratedPlanDeliverables = planningmodel.MaxGeneratedPlanDeliverables

type deliverableSource struct {
	record            workitemmodel.Record
	isTask            bool
	configRevision    int64
	nodeFlow          *configmodel.ProjectNodeFlow
	taskDeliverables  *configmodel.ProjectPlanDeliverables
	deliverableBudget *int
}

type planDeliverableBinding struct {
	nodeID string
	configmodel.ProjectPlanDeliverableGeneration
}

func planDeliverableGenerationAppliesTo(entry configmodel.ProjectPlanDeliverableGeneration, values map[string]json.RawMessage) bool {
	for _, condition := range entry.Conditions {
		if !workitemmodel.NodeConditionMatches(condition, values) {
			return false
		}
	}
	return true
}

func checkPlanDeliverableGenerationConditions(config configmodel.ProjectDefinition, source configmodel.ProjectWorkItemType, entry configmodel.ProjectPlanDeliverableGeneration) error {
	if len(entry.Conditions) == 0 {
		return nil
	}
	fields := workitemmodel.ProjectTypeFields(config, source)
	for _, condition := range entry.Conditions {
		field, bound := fields[condition.FieldID]
		if !bound || workitemmodel.ValidateRecordFieldValue(field, condition.Equals) != nil {
			return planningbiz.Invalid("invalid_project_plan_deliverable_condition", "生成条件须引用来源工作项类型已绑定的字段及其有效取值")
		}
		if slices.ContainsFunc(source.FieldBindings, func(binding configmodel.ProjectFieldBinding) bool {
			return binding.FieldID == condition.FieldID && binding.HasReadRestrictions()
		}) {
			return planningbiz.Invalid("restricted_plan_deliverable_condition_field", "交付物生成条件不能使用读取权限受限的字段")
		}
	}
	return nil
}

func (source deliverableSource) planDeliverableBindings() []planDeliverableBinding {
	var bindings []planDeliverableBinding
	if source.taskDeliverables != nil {
		for _, definition := range source.taskDeliverables.Generate {
			if planDeliverableGenerationAppliesTo(definition, source.record.Values) {
				bindings = append(bindings, planDeliverableBinding{ProjectPlanDeliverableGeneration: definition})
			}
		}
	}
	if source.nodeFlow != nil {
		for _, node := range source.nodeFlow.Nodes {
			if node.PlanDeliverables == nil {
				continue
			}
			for _, definition := range node.PlanDeliverables.Generate {
				if planDeliverableGenerationAppliesTo(definition, source.record.Values) {
					bindings = append(bindings, planDeliverableBinding{nodeID: node.ID, ProjectPlanDeliverableGeneration: definition})
				}
			}
		}
	}
	return bindings
}

func generateRecordPlanDeliverablesAtEpoch(ctx context.Context, access planAccess, source deliverableSource, epoch int64) error {
	bindings := source.planDeliverableBindings()
	if len(bindings) == 0 {
		return nil
	}
	remaining := source.deliverableBudget
	if remaining == nil {
		budget := maxGeneratedPlanDeliverables
		remaining = &budget
	}
	qRows, qErr := access.tx.QueryContext(ctx, `SELECT source_node_id,binding_id FROM record_plan_generated_deliverables
		WHERE (tenant_id,project_id,source_id,source_workflow_epoch)=($1,$2,$3,$4)`, access.tenantID(), access.projectID, source.record.ID, epoch)
	created, err := scanRows(qRows, qErr, func(row scanner) ([2]string, error) {
		var binding [2]string
		err := row.Scan(&binding[0], &binding[1])
		return binding, err
	})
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

func (binding planDeliverableBinding) recordInput(remaining *int) (workitemmodel.CreateWorkItemInput, error) {
	if *remaining == 0 {
		return workitemmodel.CreateWorkItemInput{}, conflict("plan_deliverable_generation_limit", "此次创建关联的交付物过多，请调整工作项配置")
	}
	*remaining -= 1
	title, err := workitemmodel.NormalizeTitle(binding.Title)
	if err != nil {
		return workitemmodel.CreateWorkItemInput{}, err
	}
	return workitemmodel.CreateWorkItemInput{
		TypeID:     binding.TargetTypeID,
		WorkflowID: binding.WorkflowID,
		Title:      title,
		Values:     maps.Clone(binding.Values),
	}, nil
}

const returningDeliverableBinding = ` RETURNING source_id::text,deliverable_id::text,source_workflow_id,
    source_node_id,source_config_revision,element_key`

func scanDeliverableBinding(row *sql.Row) (event.ReviewFacts, error) {
	var binding event.ReviewFacts
	err := row.Scan(&binding.SourceID, &binding.ChildID, &binding.WorkflowID, &binding.NodeID, &binding.OriginRevision, &binding.ElementKey)
	return binding, err
}

func createRecordPlanDeliverable(ctx context.Context, access planAccess, source deliverableSource, epoch int64,
	binding planDeliverableBinding, remaining *int) (workitemtx.CreatedDeliverable, error) {
	input, err := binding.recordInput(remaining)
	if err != nil {
		return workitemtx.CreatedDeliverable{}, err
	}
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return workitemtx.CreatedDeliverable{}, err
	}
	accessCtx := access.workItemAccess()
	staged, err := pipeline.StageRecordCreationTx(ctx, access.tx, workitemmodel.CreateRecordTxRequest{
		Access:         accessCtx,
		ConfigRevision: source.configRevision,
		Input:          input,
		InitialValues:  input.Values,
	}, true)
	if err != nil {
		return workitemtx.CreatedDeliverable{}, err
	}
	if staged.IsTask {
		return workitemtx.CreatedDeliverable{}, invalidGeneratedTaskDeliverable()
	}
	workflowID := ""
	if binding.nodeID != "" {
		workflowID = source.record.WorkflowID
	}
	var conclusionWorkflowID string
	var conclusionFlowConfigRevision int64
	if binding.ConclusionNodeID != "" {
		conclusionWorkflowID, conclusionFlowConfigRevision = staged.Record.WorkflowID, staged.ConfigRevision
	}
	stored, err := scanDeliverableBinding(access.tx.QueryRowContext(ctx, `INSERT INTO record_plan_generated_deliverables
		(tenant_id,project_id,source_id,source_node_id,source_workflow_id,source_workflow_epoch,binding_id,
		 source_config_revision,deliverable_id,requires_completion,conclusion_node_id,conclusion_workflow_id,
		 conclusion_flow_config_revision,conclusion_workflow_epoch,element_key,trimmable,require_conclusion)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,0,$14,$15,$16)`+returningDeliverableBinding,
		access.tenantID(), access.projectID, source.record.ID, binding.nodeID, workflowID, epoch,
		binding.ID, source.configRevision, staged.Record.ID, binding.RequireCompletion, binding.ConclusionNodeID,
		conclusionWorkflowID, conclusionFlowConfigRevision, binding.ElementKey, binding.Trimmable, binding.RequireConclusion))
	if err != nil {
		return workitemtx.CreatedDeliverable{}, err
	}
	staged.DeliverableBudget = remaining
	if err := pipeline.FinishRecordCreationTx(ctx, access.tx, accessCtx, staged, true); err != nil {
		return workitemtx.CreatedDeliverable{}, err
	}
	return workitemtx.CreatedDeliverable{Record: staged.Record, Binding: stored}, nil
}

func validatePlanDeliverableGeneration(ctx context.Context, access planAccess, source deliverableSource, remaining *int, automation bool) error {
	bindings := source.planDeliverableBindings()
	if len(bindings) == 0 {
		return nil
	}
	if remaining == nil {
		budget := maxGeneratedPlanDeliverables
		remaining = &budget
	}
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return err
	}
	accessCtx := access.workItemAccess()
	for _, binding := range bindings {
		input, err := binding.recordInput(remaining)
		if err != nil {
			return err
		}
		prepared, err := pipeline.PrepareRecordCreationTx(ctx, access.tx, workitemmodel.CreateRecordTxRequest{
			Access:         accessCtx,
			ConfigRevision: source.configRevision,
			Input:          input,
			InitialValues:  input.Values,
		}, false)
		if err != nil {
			return err
		}
		if prepared.IsTask {
			return invalidGeneratedTaskDeliverable()
		}
		createdRecord := prepared.Record
		if automation {
			if err := access.checkAutomationRecordAudience(ctx, createdRecord); err != nil {
				return err
			}
		}
		if binding.nodeID == "" && binding.RequireCompletion && statusCategory(source.record.Workflow, source.record.Status) == "done" &&
			statusCategory(createdRecord.Workflow, createdRecord.Status) != "done" {
			return planDeliverableIncomplete()
		}
		childSource := deliverableSource{
			record:           createdRecord,
			isTask:           prepared.IsTask,
			configRevision:   prepared.ConfigRevision,
			nodeFlow:         prepared.NodeFlow,
			taskDeliverables: prepared.TaskDeliverables,
		}
		if err := validatePlanDeliverableGeneration(ctx, access, childSource, remaining, automation); err != nil {
			return err
		}
	}
	return nil
}

func (access planAccess) checkAutomationRecordAudience(ctx context.Context, record workitemmodel.Record) error {
	attributes, err := json.Marshal(record.Values)
	if err != nil {
		return err
	}
	var recordID any
	if record.ID != "" {
		recordID = record.ID
	}
	var allowed bool
	err = access.tx.QueryRowContext(ctx, `SELECT project_record_audience_allows(tenant_id, project_id,
		$4::uuid, NULL, $5::jsonb, visibility_rules, NULL)
		FROM entity_types WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		access.tenantID(), access.projectID, record.TypeID, recordID, string(attributes)).Scan(&allowed)
	if err == nil && !allowed {
		return forbidden("record_audience_forbidden", "保存后的工作项将对当前身份不可见")
	}
	return err
}

func invalidGeneratedTaskDeliverable() error {
	return planningbiz.Invalid("invalid_project_plan_deliverable_generation", "自动生成的交付物须使用普通工作项类型")
}

func missingReviewElementKey() error {
	return planningbiz.Missing("review_element_not_found", "当前工作流版本中没有可用的共享评审要素")
}

func prepareAddReviewElementDeliverable(ctx context.Context, access planAccess, source workitemmodel.Record, flowConfigRevision, workflowEpoch int64,
	node configmodel.ProjectWorkflowNode, elementKey string,
) (func(context.Context) (workitemtx.CreatedDeliverable, error), error) {
	definition, err := loadProjectDefinitionSnapshot(ctx, access.tx, access.tenantID(), access.projectID, flowConfigRevision)
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(definition.ReviewElements, func(item configmodel.ProjectReviewElementDefinition) bool { return item.Key == elementKey })
	if index < 0 {
		return nil, missingReviewElementKey()
	}
	entry := definition.ReviewElements[index].Generation("")
	if plan := node.PlanDeliverables; plan != nil {
		index := slices.IndexFunc(plan.Generate, func(item configmodel.ProjectPlanDeliverableGeneration) bool { return item.ElementKey == elementKey })
		if index >= 0 {
			entry = plan.Generate[index]
		}
	}
	kind, err := workitemmodel.ConfiguredProjectType(definition, source.TypeID)
	if err != nil {
		return nil, err
	}
	if err := checkPlanDeliverableGenerationConditions(definition, kind, entry); err != nil {
		return nil, err
	}
	if !planDeliverableGenerationAppliesTo(entry, source.Values) {
		return nil, conflict("review_element_condition_unmet", "此工作项不满足评审要素的生成条件")
	}
	return func(ctx context.Context) (workitemtx.CreatedDeliverable, error) {
		if entry.ID == "" {
			id, err := platformid.NewUUIDv7()
			if err != nil {
				return workitemtx.CreatedDeliverable{}, err
			}
			entry.ID = id.String()
		}
		creation := deliverableSource{record: source, configRevision: flowConfigRevision}
		budget := maxGeneratedPlanDeliverables
		return createRecordPlanDeliverable(ctx, access, creation, workflowEpoch,
			planDeliverableBinding{nodeID: node.ID, ProjectPlanDeliverableGeneration: entry}, &budget)
	}, nil
}

func recoverTrimmedRecordReviewElement(ctx context.Context, access planAccess, deliverableID string) error {
	tx, tenantID, projectID := access.tx, access.tenantID(), access.projectID
	var sourceID string
	err := tx.QueryRowContext(ctx, `WITH candidate AS (
		SELECT g.source_id,r.deleted_at IS NULL AND r.archived_at IS NULL
			AND (g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch)
				=(r.flow_config_revision,r.flow_key,`+workitemtx.RecordWorkflowEpochForRecordSQL+`)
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
	recordWriter, err := access.requireWorkItemCommands()
	if err != nil {
		return err
	}
	if err := recordWriter.TouchRecordRevisionTx(ctx, tx, tenantID, projectID, sourceID); err != nil {
		return err
	}
	pipeline, err := access.requireWorkItemPipeline()
	if err != nil {
		return err
	}
	_, err = pipeline.ReconcileDeliverableAutomaticNodesTx(ctx, tx, workItemActor(access.actor), projectID, sourceID, deliverableID)
	return err
}

func trimReviewElementDeliverableBindingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, deliverableID string, attempt int) (event.ReviewFacts, error) {
	return scanDeliverableBinding(tx.QueryRowContext(ctx, `UPDATE record_plan_generated_deliverables SET binding_state='trimmed',trimmed_node_attempt=$4
		WHERE (tenant_id,project_id,deliverable_id)=($1,$2,$3)`+returningDeliverableBinding, tenantID, projectID, deliverableID, attempt))
}
