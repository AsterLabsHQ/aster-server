package planning

import (
	"context"
	"slices"

	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/configmodel"
)

func requireDeliverableFieldPublication(ctx context.Context, access planAccess, revision int64, record workitemcontract.Record, fields []string) error {
	if access.admin || len(fields) == 0 {
		return nil
	}
	return requireDeliverablePublication(ctx, access, revision, record, func(config *configmodel.ProjectPlanDeliverables) bool {
		return slices.ContainsFunc(config.FieldIDs, func(id string) bool { return slices.Contains(fields, id) })
	})
}

func requireDeliverableLinkPublication(ctx context.Context, access planAccess, revision int64, link workitemcontract.Link) error {
	if access.admin {
		return nil
	}
	for _, endpoint := range []struct{ id, direction string }{{link.SourceID, "outbound"}, {link.TargetID, "inbound"}} {
		record, err := findRecord(ctx, access.tx, access.tenantID(), access.projectID, endpoint.id)
		if err != nil {
			return err
		}
		port := configmodel.ProjectPlanDeliverableRelation{RelationID: link.RelationID, Direction: endpoint.direction}
		if err := requireDeliverablePublication(ctx, access, revision, record, func(config *configmodel.ProjectPlanDeliverables) bool {
			return slices.Contains(config.Relations, port)
		}); err != nil {
			return err
		}
	}
	return nil
}

func requireDeliverablePublication(ctx context.Context, access planAccess, revision int64, record workitemcontract.Record,
	matches func(*configmodel.ProjectPlanDeliverables) bool) error {
	if record.HasNodeFlow {
		reader, err := access.requireWorkItemNodeReads()
		if err != nil {
			return err
		}
		flow, err := reader.RecordNodeFlowTx(ctx, access.tx, access.tenantID(), access.projectID, record.ID)
		if err != nil {
			return err
		}
		if flow != nil && flow.NodeFlow != nil && slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
			return node.PlanDeliverables != nil && matches(node.PlanDeliverables)
		}) {
			return requireRecordSchedulePublication(ctx, access, record)
		}
	}
	if record.OwnerID == "" && !record.HasNodeFlow {
		return nil
	}
	definition, err := loadProjectDefinitionSnapshot(ctx, access.tx, access.tenantID(), access.projectID, revision)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(definition.Types, func(kind configmodel.ProjectWorkItemType) bool {
		return kind.ID == record.TypeID && kind.IsTask && kind.PlanDeliverables != nil && matches(kind.PlanDeliverables)
	}) {
		return requireRecordSchedulePublication(ctx, access, record)
	}
	return nil
}
