package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

// EventHooks exposes the producer without the field-binding and link commands.
func (s *Service) EventHooks() crossspacetx.Hooks {
	return crossspacetx.Hooks{OnProjectEvent: s.onProjectEvent}
}

// BindingHooks adds only the configuration publication command.
func (s *Service) BindingHooks() crossspacetx.Hooks {
	hooks := s.EventHooks()
	hooks.Writer.ReplaceFieldBindings = s.persistCrossSpaceFieldBindings
	return hooks
}

// Hooks wires Store-originated events and commands into this service's caller-owned transaction.
func (s *Service) Hooks() crossspacetx.Hooks {
	hooks := s.BindingHooks()
	hooks.Writer.WriteInitialLinks = s.WriteInitialLinks
	return hooks
}

func (s *Service) transactionContext(ctx context.Context) context.Context {
	return s.collaborators.WithNotificationWriter(crossspacetx.WithHooks(ctx, s.EventHooks()))
}

func (s *Service) onProjectEvent(ctx context.Context, tx *sql.Tx, event crossspacemodel.Event,
	publicPayload json.RawMessage, changes []crossspacemodel.EventFieldChange) error {
	if err := s.enqueueCrossSpaceFlowOnReviewIssueClosure(ctx, tx, event); err != nil {
		return err
	}
	switch event.Type {
	case eventmodel.RecordNodeAssigneesChangedEvent, eventmodel.RecordRolesChangedEvent, "work_item.plan_updated":
		if err := s.enqueueCrossSpaceNodeSync(ctx, tx, event); err != nil {
			return err
		}
	}
	if publicPayload != nil && eventmodel.IsCrossSpaceLinkEvent(event.Type) {
		// The link command holds both project locks through outbox and grant snapshot insertion.
		if err := s.collaborators.CaptureEventAuthorizations(ctx, tx, event.TenantID, event.EventID, publicPayload); err != nil {
			return err
		}
	}
	if eventmodel.IsCrossSpaceLinkEvent(event.Type) {
		return enqueueCrossSpaceFlowOnLinkChange(ctx, tx, event.TenantID, event.ProjectID, event.EventID, event.Data)
	}
	if event.Type == "work_item.node_activated" {
		if err := enqueueCrossSpaceFlowOnArrival(ctx, tx, event.TenantID, event.ProjectID, event.EventID, event.Resource, event.Data); err != nil {
			return err
		}
	}
	if event.Type == "work_item.workflow_migrated" {
		return enqueueCrossSpaceFlowTargetWake(ctx, tx, event.TenantID, event.ProjectID, event.Resource.ID, event.EventID, "", crossSpaceFlowEvent{})
	}
	if publicPayload != nil && event.Type == "work_item.updated" && event.Actor.CrossSpaceSyncJobID == "" && event.Actor.AutomationRunID == "" {
		var audience struct {
			Data struct {
				FieldIDs []string `json:"fieldIds"`
			} `json:"data"`
		}
		if err := json.Unmarshal(publicPayload, &audience); err != nil {
			return err
		}
		fieldIDs := make([]string, 0, len(changes))
		for _, change := range changes {
			if change.Field == "value" && slices.Contains(audience.Data.FieldIDs, change.FieldID) {
				fieldIDs = append(fieldIDs, change.FieldID)
			}
		}
		if len(fieldIDs) != 0 {
			return s.enqueueCrossSpaceSync(ctx, tx, event.TenantID, event.ProjectID, event.Resource.ID, event.EventID, event.Resource.Revision, fieldIDs)
		}
	}
	if publicPayload != nil {
		switch event.Type {
		case "work_item.status_changed", "work_item.node_activated", "work_item.node_completed":
			return s.enqueueCrossSpaceFlow(ctx, tx, event)
		}
	}
	return nil
}

func (s *Service) enqueueCrossSpaceFlowOnReviewIssueClosure(ctx context.Context, tx *sql.Tx, event crossspacemodel.Event) error {
	if event.Resource.Type != "work_item" {
		return nil
	}
	switch event.Type {
	case "work_item.status_changed", "work_item.workflow_migrated", eventmodel.RecordTypeChangedEvent,
		"work_item.archived", eventmodel.RecordTerminatedEvent, eventmodel.RecordDeletedEvent:
	default:
		return nil
	}
	source, err := s.collaborators.LoadClosedReviewGate(ctx, tx, event.TenantID, event.ProjectID, event.Resource.ID)
	if err != nil || !source.Present {
		return err
	}
	node := crossSpaceFlowEvent{WorkflowID: source.WorkflowID, NodeID: source.NodeID, Attempt: source.Attempt}
	// An event-driven action retries the original source event. A target wake
	// only reevaluates prerequisites and never grants a new action.
	_, err = tx.ExecContext(ctx, `UPDATE cross_space_sync_jobs job
		SET status='pending',code='',finished_at=NULL,next_attempt_at=clock_timestamp(),updated_at=clock_timestamp()
		FROM cross_space_flow_directions direction
		WHERE (job.tenant_id,job.target_project_id,job.target_record_id,job.target_node_id,job.target_node_attempt)
			=($1,$2,$3,$4,$5) AND job.status='skipped' AND job.code=$6 AND job.source_event_id IS NOT NULL
			AND (direction.tenant_id,direction.relation_id,direction.direction,direction.rule_revision)
				=(job.tenant_id,job.relation_id,job.direction,job.rule_revision)
			AND EXISTS (SELECT 1 FROM jsonb_array_elements(direction.rules) configured(item)
				WHERE configured.item->>'id'=job.workflow_rule_id AND COALESCE(configured.item->>'mode','')='')`,
		event.TenantID, event.ProjectID, source.RecordID, node.NodeID, node.Attempt, crossspacemodel.ReviewIssuesOpenCode)
	if err != nil {
		return err
	}
	return enqueueCrossSpaceFlowTargetWake(ctx, tx, event.TenantID, event.ProjectID, source.RecordID, event.EventID, "", node)
}
