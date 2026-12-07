package review

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/reviewkit"
)

// r is the generated child and g is its binding. The current attempt for a
// reused node ID can only count in the child workflow the binding selected.
const currentPlanDeliverableConclusionPinSQL = `g.conclusion_node_id <> ''
	AND (r.flow_key,r.flow_config_revision,` + recordWorkflowEpochForRecordSQL + `)
		= (g.conclusion_workflow_id,g.conclusion_flow_config_revision,g.conclusion_workflow_epoch)`

const selectTrimDeliverableStateSQL = `SELECT g.trimmable, EXISTS (
	SELECT 1 FROM records r
	JOIN record_node_attempts attempt ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.node_id)
		=(r.tenant_id,r.project_id,r.id,g.conclusion_node_id)
	WHERE (r.tenant_id,r.project_id,r.id)=(g.tenant_id,g.project_id,g.deliverable_id)
		AND ` + currentPlanDeliverableConclusionPinSQL + `
		AND NOT COALESCE((attempt.snapshot->>'archivedByWorkflowMigration')::boolean,false)
		AND (jsonb_typeof(attempt.snapshot->'conclusion')='object' OR jsonb_path_exists(attempt.snapshot,
			'$.votes[*] ? (exists(@.conclusionId) && !(exists(@.revokedAt)))'))
	)
	FROM record_plan_generated_deliverables g
	WHERE (g.tenant_id,g.project_id,g.source_id,g.source_node_id,g.source_config_revision,g.source_workflow_id,g.source_workflow_epoch,g.deliverable_id)
		=($1,$2,$3,$4,$5,$6,$7,$8) AND g.binding_state='attached'`

const selectExistingReviewElementSQL = `SELECT r.id, r.deleted_at IS NOT NULL
	FROM record_plan_generated_deliverables g
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=(g.tenant_id,g.project_id,g.deliverable_id)
	WHERE (g.tenant_id,g.project_id,g.source_id,g.source_workflow_epoch,g.source_node_id,g.element_key)=($1,$2,$3,$4,$5,$6)`

func (s *Service) TrimRecordReviewElement(ctx context.Context, actor Actor, projectID, recordID, nodeID string,
	input TrimRecordReviewElementInput,
) (json.RawMessage, error) {
	ctx = s.withEventHooks(ctx)
	if !platformid.IsValidUUIDv7(input.DeliverableID) {
		return nil, errs.Invalid("invalid_review_element_record", "请选择有效的要素工作项")
	}
	return s.writeRecordReviewElement(ctx, actor, projectID, recordID, nodeID, input.Revision, input.Attempt,
		RevisionPurposeTrim, eventkit.RecordReviewElementTrimmedEvent,
		func(tx *sql.Tx, scope reviewkit.ReviewNodeWriteScope) (string, error) {
			return input.DeliverableID, trimReviewElementTx(ctx, tx, scope, actor.TenantID(), projectID, nodeID, input.Attempt, input.Revision, input.DeliverableID)
		})
}

func (s *Service) AddRecordReviewElement(ctx context.Context, actor Actor, projectID, recordID, nodeID string,
	input AddRecordReviewElementInput,
) (json.RawMessage, error) {
	ctx = s.withEventHooks(ctx)
	if !configIdentifier.MatchString(input.ElementKey) {
		return nil, errs.Invalid("invalid_review_element_key", "请选择有效的共享评审要素")
	}
	return s.writeRecordReviewElement(ctx, actor, projectID, recordID, nodeID, input.Revision, input.Attempt,
		RevisionPurposeAdd, eventkit.RecordReviewElementAddedEvent,
		func(tx *sql.Tx, scope reviewkit.ReviewNodeWriteScope) (string, error) {
			return addReviewElementTx(ctx, tx, scope, actor.TenantID(), projectID, nodeID, input.Attempt, input.Revision, input.ElementKey)
		})
}

func (s *Service) writeRecordReviewElement(ctx context.Context, actor Actor, projectID, recordID, nodeID string,
	revision RecordNodeRevision, attempt int, purpose RevisionPurpose, eventType string,
	apply func(*sql.Tx, reviewkit.ReviewNodeWriteScope) (string, error),
) (json.RawMessage, error) {
	if actor.IsApplication() {
		return nil, applicationOperationForbidden()
	}
	if !platformid.IsValidUUIDv7(recordID) || !configIdentifier.MatchString(nodeID) || !revision.Valid() || attempt < 1 {
		return nil, errs.Invalid("invalid_review_element_action", "请提供有效的工作项、节点、评审操作修订号和节点轮次")
	}
	if s.collaborators.BeginCompleteReviewNodeWrite == nil {
		return nil, errCollaboratorsRequired
	}
	var result json.RawMessage
	// Add examines protected generation state. Trim deletes a work item and
	// must evaluate the complete lifecycle graph before modifying the binding.
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope, err := s.collaborators.BeginCompleteReviewNodeWrite(ctx, tx, actor, projectID, recordID, nodeID, attempt, purpose)
		if err != nil {
			return err
		}
		deliverableID, err := apply(tx, scope)
		if err != nil {
			return err
		}
		result, err = scope.FinalizeReviewElementWrite(ctx, eventType, deliverableID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func trimReviewElementTx(ctx context.Context, tx *sql.Tx, scope reviewkit.ReviewNodeWriteScope,
	tenantID, projectID, nodeID string, attempt int, expectedRevision RecordNodeRevision, deliverableID string,
) error {
	if err := scope.RequireRecordVisibility(ctx, deliverableID, false); err != nil {
		return err
	}
	var trimmable, concluded bool
	err := tx.QueryRowContext(ctx, selectTrimDeliverableStateSQL, tenantID, projectID, scope.SourceID,
		nodeID, scope.FlowConfigRevision, scope.SourceWorkflowID, scope.WorkflowEpoch, deliverableID).Scan(&trimmable, &concluded)
	if errors.Is(err, sql.ErrNoRows) {
		return errs.NotFound("review_element_not_found", "当前节点没有此评审要素")
	}
	if err != nil {
		return err
	}
	if !trimmable {
		return errs.Conflict("review_element_not_trimmable", "此评审要素不允许裁剪")
	}
	if concluded {
		return errs.Conflict("review_element_already_concluded", "已有评审结论的要素不能裁剪")
	}
	applyTrim, err := scope.PrepareTrimDeliverable(ctx, deliverableID)
	if err != nil {
		return err
	}
	if err := consumeReviewRevisionStampTx(ctx, tx, scope, tenantID, projectID, nodeID, attempt, RevisionPurposeTrim, expectedRevision); err != nil {
		return err
	}
	return applyTrim(ctx)
}

func addReviewElementTx(ctx context.Context, tx *sql.Tx, scope reviewkit.ReviewNodeWriteScope,
	tenantID, projectID, nodeID string, attempt int, expectedRevision RecordNodeRevision, elementKey string,
) (string, error) {
	var existingID string
	var deleted bool
	err := tx.QueryRowContext(ctx, selectExistingReviewElementSQL,
		tenantID, projectID, scope.SourceID, scope.WorkflowEpoch, nodeID, elementKey).Scan(&existingID, &deleted)
	if err == nil {
		if err := scope.CheckRecordVisibility(ctx, existingID, deleted); err != nil {
			if errs.HasCode(err, "record_not_found") {
				return "", missingReviewElementKey()
			}
			return "", err
		}
		return "", errs.Conflict("review_element_already_generated", "此节点已生成过该评审要素")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	prepared, err := scope.PrepareAddReviewElement(ctx, elementKey)
	if err != nil {
		return "", err
	}
	if err := consumeReviewRevisionStampTx(ctx, tx, scope, tenantID, projectID, nodeID, attempt, RevisionPurposeAdd, expectedRevision); err != nil {
		return "", err
	}
	return prepared.CreateDeliverable(ctx)
}

func missingReviewElementKey() error {
	return errs.NotFound("review_element_not_found", "当前工作流版本中没有可用的共享评审要素")
}
