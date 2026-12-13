package projectevents

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	automationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/automation"
	definitiontx "github.com/AsterLabsHQ/aster-server/internal/data/tx/definition"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

func authorizeAttribution(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID, eventType string,
	resource eventmodel.ProjectEventResource, data any, changes []workitemmodel.RecordHistoryChange, syncAudit workitemtx.CrossSpaceEventAudit,
) (eventmodel.ProjectEventWrite, error) {
	var write eventmodel.ProjectEventWrite
	if actor.TenantID() == "" || (actor.Bearer != (authz.InstallationBearer{}) && actor.Bearer.Subject() != actor.Subject) {
		return write, authz.ErrInvalidSubject
	}
	tenantID, requestID := actor.TenantID(), actor.RequestID
	cause := automationtx.CauseFrom(ctx, tx, tenantID)
	if syncAudit != nil && !syncAudit.Matches(tx, actor, projectID, eventType, resource, data, changes,
		workitemmodel.AutomationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}) {
		return write, errors.New("cross-space audit outside applied job scope")
	}
	auditor := eventmodel.ProjectEventActor{Kind: "member", MemberID: actor.MemberID()}
	if actor.IsApplication() {
		auditor = eventmodel.ProjectEventActor{Kind: "application", AppID: actor.ApplicationID(), InstallationID: actor.InstallationID()}
	}
	auditor, requestID, err := reuseAttribution(ctx, tx, tenantID, projectID, eventType, resource, auditor, requestID)
	if err != nil {
		return write, err
	}
	auditor, requestID, err = nodeStartAttribution(ctx, tx, actor, projectID, eventType, resource, data, auditor, requestID)
	if err != nil {
		return write, err
	}
	auditor, requestID, err = workitemtx.DeliverableNodeEventAttribution(ctx, tx, tenantID, actor.MemberID(), actor.IsApplication(),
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
		auditor = eventmodel.ProjectEventActor{Kind: "system", CrossSpaceSyncJobID: requestID}
	}
	return eventmodel.ProjectEventWrite{
		TenantID: tenantID, ProjectID: projectID, Type: eventType, RequestID: requestID, Actor: auditor, Resource: resource, Data: data,
		CausedByAutomationProjectID: cause.ProjectID, CausedByAutomationRunID: cause.RunID,
	}, nil
}

func reuseAttribution(ctx context.Context, tx *sql.Tx, tenantID, projectID, eventType string,
	resource eventmodel.ProjectEventResource, actor eventmodel.ProjectEventActor, requestID string,
) (eventmodel.ProjectEventActor, string, error) {
	audit, exists := definitiontx.WorkItemTypeReuseAuditFrom(ctx)
	if !exists {
		return actor, requestID, nil
	}
	if tx == nil || audit.Tx != tx || audit.TenantID == "" || audit.TenantID != tenantID ||
		audit.ProjectID == "" || audit.ProjectID != projectID || audit.MemberID == "" || audit.MemberID != actor.MemberID ||
		actor.Kind != "member" || !platformid.IsValidUUIDv7(audit.ID) || !audit.Permits(eventType, resource.Type, resource.ID) {
		return eventmodel.ProjectEventActor{}, "", errors.New("work item type reuse audit outside worker scope")
	}
	return eventmodel.ProjectEventActor{Kind: "system", WorkItemTypeReuseID: audit.ID}, "work-item-type-reuse:" + audit.ID, nil
}

func nodeStartAttribution(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID, eventType string,
	resource eventmodel.ProjectEventResource, data any, auditor eventmodel.ProjectEventActor, requestID string,
) (eventmodel.ProjectEventActor, string, error) {
	proof, exists := planningtx.NodeStartEventProofFrom(ctx)
	if !exists {
		return auditor, requestID, nil
	}
	body, payloadOK := data.(map[string]any)
	if tx == nil || proof.Tx != tx || actor.TenantID() != proof.TenantID || projectID != proof.ProjectID ||
		auditor.Kind != "member" || !actor.IsSystem() ||
		eventType != "work_item.node_activated" || resource.Type != "work_item" || resource.ID != proof.RecordID ||
		resource.Revision != proof.Revision || !payloadOK || len(body) != 3 || body["nodeId"] != proof.NodeID ||
		body["attempt"] != proof.Attempt || body["workflowId"] != proof.WorkflowID {
		return eventmodel.ProjectEventActor{}, "", errors.New("node start event is outside reconciliation scope")
	}
	return eventmodel.ProjectEventActor{Kind: "system"}, planningmodel.CrossProjectNodeStartActorID, nil
}

func automationAttribution(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string,
	auditor eventmodel.ProjectEventActor, requestID string,
) (eventmodel.ProjectEventActor, string, error) {
	automationActor := automationmodel.Actor{
		TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID,
		AppID: actor.ApplicationID(), InstallationID: actor.InstallationID(), TokenDigest: actor.Bearer.TokenDigest(),
	}
	if automationtx.InstallationExecutionForActor(ctx, automationActor) == nil {
		return auditor, requestID, nil
	}
	command := automationtx.ActionExecutionForActor(ctx, automationActor)
	if command == nil || !command.MatchesProject(tx, automationActor, projectID) || command.DryRun || command.RunID == "" ||
		auditor.Kind != "application" {
		return eventmodel.ProjectEventActor{}, "", automationmodel.AuthorityUnavailable()
	}
	auditor.AutomationRunID = command.RunID
	if requestID == "" {
		requestID = command.RunID
	}
	return auditor, requestID, nil
}
