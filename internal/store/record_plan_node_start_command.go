package store

import (
	"context"
	"database/sql"
	"errors"
)

// nodeStartReconciliation is issued from a locked queue target or after
// reading the current dependents of a completion in the same project.
type nodeStartReconciliation struct {
	tx                            *sql.Tx
	tenantID, projectID, recordID string
	cause                         automationCause
}

func (command nodeStartReconciliation) reconcile(ctx context.Context) error {
	actor := Principal{TenantID: command.tenantID}
	return reconcileRecordNodeStartAttemptsWithCauses(ctx, command.tx, actor,
		command.projectID, command.recordID, false, true, &command)
}

type nodeStartEventKey struct{}

type nodeStartEventProof struct {
	command            nodeStartReconciliation
	revision           int64
	workflowID, nodeID string
	attempt            int
}

func (command nodeStartReconciliation) appendActivations(ctx context.Context, record Record, attempts []RecordNodeAttempt) error {
	if record.ID != command.recordID {
		return errors.New("node start record is outside reconciliation scope")
	}
	for _, attempt := range attempts {
		if attempt.State != nodeActive {
			continue
		}
		proof := nodeStartEventProof{command: command, revision: record.Revision,
			workflowID: record.WorkflowID, nodeID: attempt.NodeID, attempt: attempt.Attempt}
		eventContext := context.WithValue(ctx, nodeStartEventKey{}, proof)
		cause := mergeAutomationCause(command.cause, attempt.AutomationCause)
		eventContext = withAutomationCause(eventContext, command.tx, command.tenantID, cause)
		actor := Principal{TenantID: command.tenantID}
		if err := appendRecordNodeActivated(eventContext, command.tx, actor, command.projectID, record, attempt); err != nil {
			return err
		}
	}
	return nil
}

func nodeStartEventAttribution(ctx context.Context, tx *sql.Tx, principal Principal, projectID, eventType string,
	resource eventResource, data any, actor eventActor, requestID string) (eventActor, string, error) {
	proof, ok := ctx.Value(nodeStartEventKey{}).(nodeStartEventProof)
	if !ok {
		return actor, requestID, nil
	}
	command := proof.command
	body, payloadOK := data.(map[string]any)
	if tx == nil || command.tx != tx || principal.TenantID != command.tenantID || projectID != command.projectID ||
		actor.Kind != "member" || principal.MemberID != "" || principal.IsApplication() ||
		eventType != "work_item.node_activated" || resource.Type != "work_item" || resource.ID != command.recordID ||
		resource.Revision != proof.revision || !payloadOK || len(body) != 3 || body["nodeId"] != proof.nodeID ||
		body["attempt"] != proof.attempt || body["workflowId"] != proof.workflowID {
		return eventActor{}, "", errors.New("node start event is outside reconciliation scope")
	}
	return eventActor{Kind: "system"}, crossProjectNodeStartActorID, nil
}
