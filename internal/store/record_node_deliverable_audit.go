package store

import (
	"context"
	"database/sql"
	"errors"
)

type deliverableNodeAuditKey struct{}
type deliverableNodeWakeAuditKey struct{}

// Provenance for already selected node events. It grants no write authority.
type deliverableNodeAuditScope struct {
	tx                  *sql.Tx
	tenantID, projectID string
}

func (scope deliverableNodeAuditScope) matches(tx *sql.Tx, actor Principal, projectID string) bool {
	return scope.tx != nil && scope.tx == tx && scope.tenantID == actor.TenantID && scope.projectID == projectID &&
		actor.MemberID == "" && !actor.IsApplication()
}

type deliverableNodeAudit struct {
	scope                deliverableNodeAuditScope
	resource             eventResource
	workflowID           string
	completed            recordNodeAttemptRef
	activated            map[recordNodeAttemptRef]bool
	statusFrom, statusTo string
}

func (command deliverableNodeCompletion) auditScope() deliverableNodeAuditScope {
	return deliverableNodeAuditScope{tx: command.tx, tenantID: command.tenantID, projectID: command.projectID}
}

func (command deliverableNodeCompletion) completionAudit(before Record, mutation recordNodeMutation, activated []RecordNodeAttempt) deliverableNodeAudit {
	audit := newDeliverableNodeAudit(command.auditScope(), mutation.record, activated)
	audit.resource.Revision++
	audit.completed = command.attempt
	audit.statusFrom, audit.statusTo = before.Status, mutation.record.Status
	return audit
}

func newDeliverableNodeAudit(scope deliverableNodeAuditScope, record Record, activated []RecordNodeAttempt) deliverableNodeAudit {
	audit := deliverableNodeAudit{
		scope: scope, resource: recordResource(record), workflowID: record.WorkflowID,
		activated: make(map[recordNodeAttemptRef]bool),
	}
	for _, attempt := range activated {
		if attempt.State == nodeActive {
			audit.activated[recordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt}] = true
		}
	}
	return audit
}

func withDeliverableNodeAudit(ctx context.Context, audit deliverableNodeAudit) context.Context {
	return context.WithValue(ctx, deliverableNodeAuditKey{}, audit)
}

func withDeliverableNodeWakeAudit(ctx context.Context, command deliverableNodeCompletion) context.Context {
	return context.WithValue(ctx, deliverableNodeWakeAuditKey{}, command.auditScope())
}

func bindDeliverableWakeActivationAudit(ctx context.Context, tx *sql.Tx, actor Principal, projectID string,
	record Record, attempts []RecordNodeAttempt) context.Context {
	scope, ok := ctx.Value(deliverableNodeWakeAuditKey{}).(deliverableNodeAuditScope)
	if !ok || !scope.matches(tx, actor, projectID) {
		return ctx
	}
	return withDeliverableNodeAudit(ctx, newDeliverableNodeAudit(scope, record, attempts))
}

func deliverableNodeActivationInheritsCause(ctx context.Context, tx *sql.Tx, actor Principal, projectID string,
	record Record, attempt RecordNodeAttempt) bool {
	audit, ok := ctx.Value(deliverableNodeAuditKey{}).(deliverableNodeAudit)
	return ok && audit.scope.matches(tx, actor, projectID) && audit.resource == recordResource(record) &&
		audit.workflowID == record.WorkflowID && audit.activated[recordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt}]
}

func deliverableNodeEventAttribution(ctx context.Context, tx *sql.Tx, principal Principal, projectID, eventType string,
	resource eventResource, data any, actor eventActor, requestID string) (eventActor, string, error) {
	audit, ok := ctx.Value(deliverableNodeAuditKey{}).(deliverableNodeAudit)
	if !ok {
		return actor, requestID, nil
	}
	if !audit.scope.matches(tx, principal, projectID) || actor.Kind != "member" || resource != audit.resource ||
		!audit.permits(eventType, data) {
		return eventActor{}, "", errors.New("automatic deliverable node audit outside completion or activation scope")
	}
	return eventActor{Kind: "system"}, deliverableAutomaticNodeActorID, nil
}

func (audit deliverableNodeAudit) permits(eventType string, data any) bool {
	fields, ok := data.(map[string]any)
	if !ok {
		return false
	}
	switch eventType {
	case "work_item.node_completed", "work_item.node_activated":
		nodeID, _ := fields["nodeId"].(string)
		attempt, _ := fields["attempt"].(int)
		if fields["workflowId"] != audit.workflowID || nodeID == "" || attempt < 1 {
			return false
		}
		ref := recordNodeAttemptRef{NodeID: nodeID, Attempt: attempt}
		if eventType == "work_item.node_completed" {
			return ref == audit.completed && fields["completionTrigger"] == "deliverables"
		}
		return audit.activated[ref]
	case "work_item.status_changed":
		return audit.statusFrom != audit.statusTo && fields["previousStatus"] == audit.statusFrom && fields["status"] == audit.statusTo
	default:
		return false
	}
}
