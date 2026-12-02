package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
)

type eventResource struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	Revision int64  `json:"revision,omitempty"`
}

type eventActor struct {
	Kind                string `json:"kind"`
	MemberID            string `json:"memberId,omitempty"`
	AppID               string `json:"applicationId,omitempty"`
	InstallationID      string `json:"installationId,omitempty"`
	AutomationRunID     string `json:"automationRunId,omitempty"`
	CrossSpaceSyncJobID string `json:"crossSpaceSyncJobId,omitempty"`
	WorkItemTypeReuseID string `json:"workItemTypeReuseId,omitempty"`
}

func principalEventActor(principal Principal) eventActor {
	if principal.crossSpaceSync != nil {
		return eventActor{Kind: "system", CrossSpaceSyncJobID: principal.crossSpaceSync.jobID}
	}
	if principal.IsApplication() {
		return eventActor{Kind: "application", AppID: principal.AppID, InstallationID: principal.InstallationID}
	}
	return eventActor{Kind: "member", MemberID: principal.MemberID}
}

type eventEnvelope struct {
	EventID       string        `json:"event_id"`
	Type          string        `json:"type"`
	SchemaVersion int           `json:"schema_version"`
	OccurredAt    time.Time     `json:"occurred_at"`
	TenantID      string        `json:"tenant_id"`
	ProjectID     string        `json:"project_id"`
	Actor         eventActor    `json:"actor"`
	Resource      eventResource `json:"resource"`
	Data          any           `json:"data"`
}

func recordResource(record Record) eventResource {
	return eventResource{Type: "work_item", ID: record.ID, Revision: record.Revision}
}

func appendEvent(ctx context.Context, tx *sql.Tx, principal Principal, projectID, eventType string, resource eventResource, data any) error {
	return appendEventWithChanges(ctx, tx, principal, projectID, eventType, resource, data, nil)
}

func appendEventWithChanges(ctx context.Context, tx *sql.Tx, principal Principal, projectID, eventType string, resource eventResource, data any, changes []RecordHistoryChange) error {
	return appendProjectEventWithChanges(ctx, tx, principal, projectID, eventType, resource, data, changes, nil)
}

func appendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, principal Principal, projectID, eventType string,
	resource eventResource, data any, changes []RecordHistoryChange, fieldAudit *crossSpaceFieldAudit,
) error {
	if fieldAudit != nil && !fieldAudit.matches(tx, principal, projectID, eventType, resource, data, changes) {
		return errors.New("cross-space field audit outside applied job scope")
	}
	requestID := principal.RequestID
	if identity := principal.crossSpaceSync; identity != nil {
		if identity.tx != tx || identity.projectID != projectID || identity.recordID != resource.ID ||
			identity.jobID == "" || (resource.Type != "work_item" && (identity.assignment == nil || resource.Type != "work_item_plan")) {
			return errors.New("cross-space sync audit outside job scope")
		}
		switch {
		case identity.assignment != nil:
			if !validCrossSpaceNodeSyncAudit(identity, eventType, resource, data, changes) {
				return errors.New("cross-space sync audit contains an event outside node assignment job scope")
			}
		case identity.nodeID != "":
			if !validCrossSpaceNodeAudit(identity, eventType, data, changes) {
				return errors.New("cross-space sync audit contains an event outside node job scope")
			}
		case identity.transitionTo != "":
			if eventType == "work_item.archived" && identity.permitsTransitionArchive(resource, data, changes) {
				break
			}
			transition, ok := data.(map[string]any)
			if !ok || eventType != "work_item.status_changed" || len(changes) != 0 ||
				transition["previousStatus"] != identity.transitionFrom || transition["status"] != identity.transitionTo {
				return errors.New("cross-space sync audit contains a transition outside job scope")
			}
		default:
			return errors.New("cross-space sync audit has no status or node operation")
		}
		requestID = identity.jobID
	}
	actor, requestID, err := projectEventAttribution(ctx, tx, principal, projectID, eventType, resource, requestID)
	if err != nil {
		return err
	}
	actor, requestID, err = nodeStartEventAttribution(ctx, tx, principal, projectID, eventType, resource, data, actor, requestID)
	if err != nil {
		return err
	}
	actor, requestID, err = deliverableNodeEventAttribution(ctx, tx, principal, projectID, eventType, resource, data, actor, requestID)
	if err != nil {
		return err
	}
	if execution := automationExecutionForActor(ctx, principal); execution != nil {
		command := automationActionFrom(ctx, principal)
		if command == nil || !command.matchesProject(tx, principal, projectID) || command.dryRun || command.runID == "" ||
			actor.Kind != "application" {
			return automationAuthorityUnavailable()
		}
		actor.AutomationRunID = command.runID
		if requestID == "" {
			requestID = command.runID
		}
	}
	event := eventEnvelope{
		EventID: uuid.NewString(), Type: eventType, SchemaVersion: 1, OccurredAt: time.Now().UTC().Truncate(time.Microsecond),
		TenantID: principal.TenantID, ProjectID: projectID, Actor: actor, Resource: resource, Data: data,
	}
	if fieldAudit != nil {
		event.Actor = eventActor{Kind: "system", CrossSpaceSyncJobID: fieldAudit.jobID}
		requestID = fieldAudit.jobID
	}
	details, err := json.Marshal(data)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	publicPayload, err := snapshotCustomerEvent(ctx, tx, event, payload)
	if err != nil {
		return err
	}
	var privateChanges, customerPayload any
	if len(changes) > 0 {
		encoded, err := json.Marshal(changes)
		if err != nil {
			return err
		}
		privateChanges = string(encoded)
	}
	if publicPayload != nil {
		customerPayload = string(publicPayload)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO audit_events (id, tenant_id, project_id, actor_member_id,
		actor_application_id, actor_installation_id, actor_automation_run_id, actor_cross_space_sync_job_id,
		caused_by_automation_project_id, caused_by_automation_run_id, request_id, event_type, resource_type,
		resource_id, resource_revision, details, occurred_at, private_changes, actor_work_item_type_reuse_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, NULLIF($15::bigint, 0), $16, $17, $18, $19)`,
		event.EventID, principal.TenantID, projectID, eventActorID(event.Actor.MemberID), eventActorID(event.Actor.AppID),
		eventActorID(event.Actor.InstallationID), eventActorID(event.Actor.AutomationRunID),
		eventActorID(event.Actor.CrossSpaceSyncJobID), eventActorID(principal.automationCause.ProjectID),
		eventActorID(principal.automationCause.RunID), requestID, eventType, resource.Type, resource.ID,
		resource.Revision, string(details), event.OccurredAt, privateChanges, eventActorID(event.Actor.WorkItemTypeReuseID)); err != nil {
		return err
	}
	// A project lock precedes outbox allocation. Position orders writes within a project, not across projects.
	if _, err := tx.ExecContext(ctx, `INSERT INTO event_outbox (event_id, tenant_id, project_id, event_type,
		schema_version, payload, occurred_at, customer_visible, customer_payload)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, event.EventID, event.TenantID, event.ProjectID, event.Type,
		event.SchemaVersion, string(payload), event.OccurredAt, publicPayload != nil, customerPayload); err != nil {
		return err
	}
	if err := appendFollowerNotificationsForEvent(ctx, tx, event); err != nil {
		return err
	}
	if err := appendCommentMentionNotificationsForEvent(ctx, tx, event); err != nil {
		return err
	}
	if err := appendReviewIssueNotificationsForEvent(ctx, tx, event); err != nil {
		return err
	}
	if err := appendRecordImportCompletedNotification(ctx, tx, event); err != nil {
		return err
	}
	if err := enqueueCrossSpaceFlowOnReviewIssueClosure(ctx, tx, event); err != nil {
		return err
	}
	switch eventType {
	case recordNodeAssigneesChangedEvent, recordRolesChangedEvent, "work_item.plan_updated":
		if event.Actor.CrossSpaceSyncJobID == "" {
			if err := enqueueCrossSpaceNodeSync(ctx, tx, principal, projectID, eventType, resource, event.EventID, data); err != nil {
				return err
			}
		}
	}
	if publicPayload != nil && isCrossSpaceLinkEvent(eventType) {
		// The link command holds both project locks through outbox and grant snapshot insertion.
		_, err = tx.ExecContext(ctx, `SELECT capture_cross_space_event_authorizations($1, $2,
			$3::jsonb #>> '{data,sourceProjectId}', $3::jsonb #>> '{data,targetProjectId}')`,
			event.TenantID, event.EventID, string(publicPayload))
		if err != nil {
			return err
		}
	}
	if isCrossSpaceLinkEvent(eventType) {
		return enqueueCrossSpaceFlowOnLinkChange(ctx, tx, principal.TenantID, projectID, event.EventID, data)
	}
	if eventType == "work_item.node_activated" {
		if err := enqueueCrossSpaceFlowOnArrival(ctx, tx, principal.TenantID, projectID, event.EventID, resource, data); err != nil {
			return err
		}
	}
	if eventType == "work_item.workflow_migrated" {
		return enqueueCrossSpaceFlowTargetWake(ctx, tx, principal.TenantID, projectID, resource.ID, event.EventID, "", crossSpaceFlowEvent{})
	}
	if publicPayload != nil && eventType == "work_item.updated" && event.Actor.CrossSpaceSyncJobID == "" && event.Actor.AutomationRunID == "" {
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
			return enqueueCrossSpaceSync(ctx, tx, principal, projectID, resource.ID, event.EventID, resource.Revision, fieldIDs)
		}
	}
	if publicPayload != nil {
		switch eventType {
		case "work_item.status_changed", "work_item.node_activated", "work_item.node_completed":
			return enqueueCrossSpaceFlow(ctx, tx, principal, projectID, eventType, resource, event.EventID, data, event.Actor.Kind == "system")
		}
	}
	return nil
}

func validCrossSpaceNodeAudit(identity *crossSpaceSyncAuthority, eventType string, data any, changes []RecordHistoryChange) bool {
	event, ok := data.(map[string]any)
	if !ok || len(changes) != 0 || identity.nodeAttempt < 1 || identity.transitionTo != "" {
		return false
	}
	switch eventType {
	case "work_item.node_completed":
		return event["nodeId"] == identity.nodeID && event["attempt"] == identity.nodeAttempt && event["workflowId"] == identity.nodeWorkflowID
	case "work_item.node_activated":
		nodeID, _ := event["nodeId"].(string)
		attempt, _ := event["attempt"].(int)
		return attempt > 0 && identity.nodeActivations[nodeID] == attempt && event["workflowId"] == identity.nodeWorkflowID
	case "work_item.status_changed":
		from, _ := event["previousStatus"].(string)
		to, _ := event["status"].(string)
		return from != to && from == identity.nodeStatusFrom && to == identity.nodeStatusTo
	default:
		return false
	}
}

func eventActorID(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

func snapshotCustomerEvent(ctx context.Context, tx *sql.Tx, event eventEnvelope, payload []byte) (json.RawMessage, error) {
	if _, supported := subscriptionEventTypes[event.Type]; !supported {
		return nil, nil
	}
	projected, err := projectSubscriptionEvent(payload)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(projected)
	if err != nil {
		return nil, err
	}
	var snapshot []byte
	projector := `SELECT project_customer_event($1, $2, $3, $4::jsonb)`
	if isRecordRecycleEvent(event.Type) {
		projector = `SELECT project_customer_record_recycle_event($1, $2, $3, $4::jsonb, true)`
	}
	err = tx.QueryRowContext(ctx, projector,
		event.TenantID, event.ProjectID, event.Type, string(encoded)).Scan(&snapshot)
	if err != nil || snapshot == nil {
		return nil, err
	}
	return snapshot, nil
}

func (s *Store) write(ctx context.Context, principal Principal, projectID string, fn func(*sql.Tx, int64) error) error {
	return s.writeProject(ctx, principal, projectID, "", fn)
}

func (s *Store) writeProject(ctx context.Context, principal Principal, projectID, applicationScope string, fn func(*sql.Tx, int64) error) error {
	return s.writeProjectWithTenantGuard(ctx, principal, projectID, applicationScope, false, fn)
}

func (s *Store) writeProjectWithTenantGuard(ctx context.Context, principal Principal, projectID, applicationScope string, guardTenant bool, fn func(*sql.Tx, int64) error) error {
	return s.writeProjectWithTenantGuardOptions(ctx, principal, projectID, applicationScope, guardTenant, nil, fn)
}

func (s *Store) writeProjectWithTenantGuardOptions(ctx context.Context, principal Principal, projectID, applicationScope string,
	guardTenant bool, options *sql.TxOptions, fn func(*sql.Tx, int64) error,
) error {
	tx, err := s.db.BeginTx(ctx, options)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if guardTenant {
		if err := lockTenantDirectory(ctx, tx, principal.TenantID, false); err != nil {
			return err
		}
	}
	revision, err := projectRevisionForScope(ctx, tx, principal, projectID, applicationScope, true)
	if err != nil {
		return err
	}
	if revision == 0 {
		return conflict("project_unpublished", "项目配置尚未发布")
	}
	if err := fn(tx, revision); err != nil {
		return err
	}
	return tx.Commit()
}
