package projectevents

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/contracts/automationcontract"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/authz"
	"ones.local/backend/internal/kernel/events"
	platformid "ones.local/backend/internal/platform/id"
)

func authorizeAttribution(ctx context.Context, tx *sql.Tx, actor workitemcontract.Actor, projectID, eventType string,
	resource events.ProjectEventResource, data any, changes []workitemcontract.RecordHistoryChange, syncAudit workitemcontract.CrossSpaceEventAudit,
) (events.ProjectEventWrite, error) {
	var write events.ProjectEventWrite
	if actor.TenantID() == "" || (actor.Bearer != (authz.InstallationBearer{}) && actor.Bearer.Subject() != actor.Subject) {
		return write, authz.ErrInvalidSubject
	}
	tenantID, requestID := actor.TenantID(), actor.RequestID
	cause := automationcontract.CauseFrom(ctx, tx, tenantID)
	if syncAudit != nil && !syncAudit.Matches(tx, actor, projectID, eventType, resource, data, changes,
		workitemcontract.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}) {
		return write, errors.New("cross-space audit outside applied job scope")
	}
	auditor := events.ProjectEventActor{Kind: "member", MemberID: actor.MemberID()}
	if actor.IsApplication() {
		auditor = events.ProjectEventActor{Kind: "application", AppID: actor.ApplicationID(), InstallationID: actor.InstallationID()}
	}
	auditor, requestID, err := reuseAttribution(ctx, tx, tenantID, projectID, eventType, resource, auditor, requestID)
	if err != nil {
		return write, err
	}
	auditor, requestID, err = nodeStartAttribution(ctx, tx, actor, projectID, eventType, resource, data, auditor, requestID)
	if err != nil {
		return write, err
	}
	auditor, requestID, err = workitemcontract.DeliverableNodeEventAttribution(ctx, tx, tenantID, actor.MemberID(), actor.IsApplication(),
		projectID, eventType, resource, data, auditor, requestID)
	if err != nil {
		return write, err
	}
	auditor, requestID, err = automationAttribution(ctx, tx, actor, projectID, auditor, requestID)
	if err != nil {
		return write, err
	}
	if syncAudit != nil {
		requestID = syncAudit.SyncJobID()
		auditor = events.ProjectEventActor{Kind: "system", CrossSpaceSyncJobID: requestID}
	}
	return events.ProjectEventWrite{
		TenantID: tenantID, ProjectID: projectID, Type: eventType, RequestID: requestID, Actor: auditor, Resource: resource, Data: data,
		CausedByAutomationProjectID: cause.ProjectID, CausedByAutomationRunID: cause.RunID,
	}, nil
}

func reuseAttribution(ctx context.Context, tx *sql.Tx, tenantID, projectID, eventType string,
	resource events.ProjectEventResource, actor events.ProjectEventActor, requestID string,
) (events.ProjectEventActor, string, error) {
	audit, exists := definitioncontract.WorkItemTypeReuseAuditFrom(ctx)
	if !exists {
		return actor, requestID, nil
	}
	if tx == nil || audit.Tx != tx || audit.TenantID == "" || audit.TenantID != tenantID ||
		audit.ProjectID == "" || audit.ProjectID != projectID || audit.MemberID == "" || audit.MemberID != actor.MemberID ||
		actor.Kind != "member" || !platformid.IsValidUUIDv7(audit.ID) || !audit.Permits(eventType, resource.Type, resource.ID) {
		return events.ProjectEventActor{}, "", errors.New("work item type reuse audit outside worker scope")
	}
	return events.ProjectEventActor{Kind: "system", WorkItemTypeReuseID: audit.ID}, "work-item-type-reuse:" + audit.ID, nil
}

func nodeStartAttribution(ctx context.Context, tx *sql.Tx, actor workitemcontract.Actor, projectID, eventType string,
	resource events.ProjectEventResource, data any, auditor events.ProjectEventActor, requestID string,
) (events.ProjectEventActor, string, error) {
	proof, exists := planningcontract.NodeStartEventProofFrom(ctx)
	if !exists {
		return auditor, requestID, nil
	}
	body, payloadOK := data.(map[string]any)
	if tx == nil || proof.Tx != tx || actor.TenantID() != proof.TenantID || projectID != proof.ProjectID ||
		auditor.Kind != "member" || !actor.IsSystem() ||
		eventType != "work_item.node_activated" || resource.Type != "work_item" || resource.ID != proof.RecordID ||
		resource.Revision != proof.Revision || !payloadOK || len(body) != 3 || body["nodeId"] != proof.NodeID ||
		body["attempt"] != proof.Attempt || body["workflowId"] != proof.WorkflowID {
		return events.ProjectEventActor{}, "", errors.New("node start event is outside reconciliation scope")
	}
	return events.ProjectEventActor{Kind: "system"}, planningcontract.CrossProjectNodeStartActorID, nil
}

func automationAttribution(ctx context.Context, tx *sql.Tx, actor workitemcontract.Actor, projectID string,
	auditor events.ProjectEventActor, requestID string,
) (events.ProjectEventActor, string, error) {
	automationActor := automationcontract.Actor{
		TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID,
		AppID: actor.ApplicationID(), InstallationID: actor.InstallationID(), TokenDigest: actor.Bearer.TokenDigest(),
	}
	if automationcontract.InstallationExecutionForActor(ctx, automationActor) == nil {
		return auditor, requestID, nil
	}
	command := automationcontract.ActionExecutionForActor(ctx, automationActor)
	if command == nil || !command.MatchesProject(tx, automationActor, projectID) || command.DryRun || command.RunID == "" ||
		auditor.Kind != "application" {
		return events.ProjectEventActor{}, "", automationcontract.AuthorityUnavailable()
	}
	auditor.AutomationRunID = command.RunID
	if requestID == "" {
		requestID = command.RunID
	}
	return auditor, requestID, nil
}
