package workitem

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

type deliverableNodeAuditKey struct{}

type deliverableNodeWakeAuditKey struct{}

// DeliverableNodeAuditScope binds automatic deliverable node event attribution to one tx and project.
type DeliverableNodeAuditScope struct {
	Tx        *sql.Tx
	TenantID  string
	ProjectID string
}

// Matches verifies that the current transaction, tenant/system actor, and project match scope.
func (scope DeliverableNodeAuditScope) Matches(tx *sql.Tx, tenantID, memberID string, isApplication bool, projectID string) bool {
	return scope.Tx != nil && scope.Tx == tx && scope.TenantID == tenantID && scope.ProjectID == projectID &&
		memberID == "" && !isApplication
}

// DeliverableNodeAudit attests the exact automatic deliverable node completion/activation events.
type DeliverableNodeAudit struct {
	Scope            DeliverableNodeAuditScope
	Resource         workitemmodel.ProjectEventResource
	WorkflowID       string
	Completed        workitemmodel.RecordNodeAttemptRef
	Activated        map[workitemmodel.RecordNodeAttemptRef]bool
	StatusFrom       string
	StatusTo         string
	StatusToCategory string
}

// NewDeliverableNodeAudit builds an activation-only audit scope for woken attempts.
func NewDeliverableNodeAudit(scope DeliverableNodeAuditScope, record workitemmodel.Record, activated []configmodel.RecordNodeAttempt) DeliverableNodeAudit {
	audit := DeliverableNodeAudit{
		Scope:      scope,
		Resource:   workitemmodel.ProjectEventResource{Type: "work_item", ID: record.ID, Revision: record.Revision},
		WorkflowID: record.WorkflowID,
		Activated:  make(map[workitemmodel.RecordNodeAttemptRef]bool),
	}
	for _, attempt := range activated {
		if attempt.State == workitemmodel.NodeActive {
			audit.Activated[workitemmodel.RecordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt}] = true
		}
	}
	return audit
}

// WithDeliverableNodeAudit attaches audit to ctx.
func WithDeliverableNodeAudit(ctx context.Context, audit DeliverableNodeAudit) context.Context {
	return context.WithValue(ctx, deliverableNodeAuditKey{}, audit)
}

// WithDeliverableNodeWakeAudit attaches a wake scope to ctx so woken plan-node activations inherit system attribution.
func WithDeliverableNodeWakeAudit(ctx context.Context, scope DeliverableNodeAuditScope) context.Context {
	return context.WithValue(ctx, deliverableNodeWakeAuditKey{}, scope)
}

// BindDeliverableWakeActivationAudit upgrades a wake scope on ctx into a concrete DeliverableNodeAudit for attempts.
func BindDeliverableWakeActivationAudit(ctx context.Context, tx *sql.Tx, tenantID, memberID string, isApplication bool, projectID string,
	record workitemmodel.Record, attempts []configmodel.RecordNodeAttempt) context.Context {
	scope, ok := ctx.Value(deliverableNodeWakeAuditKey{}).(DeliverableNodeAuditScope)
	if !ok || !scope.Matches(tx, tenantID, memberID, isApplication, projectID) {
		return ctx
	}
	return WithDeliverableNodeAudit(ctx, NewDeliverableNodeAudit(scope, record, attempts))
}

// DeliverableNodeActivationInheritsCause reports whether attempt is an audited deliverable wake activation.
func DeliverableNodeActivationInheritsCause(ctx context.Context, tx *sql.Tx, tenantID, memberID string, isApplication bool, projectID string,
	record workitemmodel.Record, attempt configmodel.RecordNodeAttempt) bool {
	audit, ok := ctx.Value(deliverableNodeAuditKey{}).(DeliverableNodeAudit)
	res := workitemmodel.ProjectEventResource{Type: "work_item", ID: record.ID, Revision: record.Revision}
	return ok && audit.Scope.Matches(tx, tenantID, memberID, isApplication, projectID) && audit.Resource == res &&
		audit.WorkflowID == record.WorkflowID && audit.Activated[workitemmodel.RecordNodeAttemptRef{NodeID: attempt.NodeID, Attempt: attempt.Attempt}]
}

// DeliverableNodeEventAttribution rewrites member-actor attribution to system for audited deliverable node events.
func DeliverableNodeEventAttribution(ctx context.Context, tx *sql.Tx, tenantID, memberID string, isApplication bool, projectID, eventType string,
	resource workitemmodel.ProjectEventResource, data any, actor eventmodel.ProjectEventActor, requestID string) (eventmodel.ProjectEventActor, string, error) {
	audit, ok := ctx.Value(deliverableNodeAuditKey{}).(DeliverableNodeAudit)
	if !ok {
		return actor, requestID, nil
	}
	if !audit.Scope.Matches(tx, tenantID, memberID, isApplication, projectID) || actor.Kind != "member" || resource != audit.Resource ||
		!audit.permits(eventType, data) {
		return eventmodel.ProjectEventActor{}, "", errors.New("automatic deliverable node audit outside completion or activation scope")
	}
	return eventmodel.ProjectEventActor{Kind: "system"}, workitemmodel.DeliverableAutomaticNodeActorID, nil
}

func (audit DeliverableNodeAudit) permits(eventType string, data any) bool {
	fields, ok := data.(map[string]any)
	if !ok {
		return false
	}
	switch eventType {
	case "work_item.node_completed", "work_item.node_activated":
		nodeID, _ := fields["nodeId"].(string)
		attempt, _ := fields["attempt"].(int)
		if fields["workflowId"] != audit.WorkflowID || nodeID == "" || attempt < 1 {
			return false
		}
		ref := workitemmodel.RecordNodeAttemptRef{NodeID: nodeID, Attempt: attempt}
		if eventType == "work_item.node_completed" {
			return ref == audit.Completed && fields["completionTrigger"] == "deliverables"
		}
		return audit.Activated[ref]
	case "work_item.status_changed":
		if audit.StatusFrom == audit.StatusTo || fields["previousStatus"] != audit.StatusFrom || fields["status"] != audit.StatusTo {
			return false
		}
		if audit.StatusToCategory == "" {
			return len(fields) == 2
		}
		return len(fields) == 3 && fields["statusCategory"] == audit.StatusToCategory
	default:
		return false
	}
}
