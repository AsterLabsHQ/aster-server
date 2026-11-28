package store

import (
	"context"
	"slices"
)

func requireDeliverableFieldPublication(ctx context.Context, access recordAccess, revision int64, record Record, fields []string) error {
	if access.admin || len(fields) == 0 {
		return nil
	}
	return requireDeliverablePublication(ctx, access, revision, record, func(config *SpacePlanDeliverables) bool {
		return slices.ContainsFunc(config.FieldIDs, func(id string) bool { return slices.Contains(fields, id) })
	})
}

func requireDeliverableLinkPublication(ctx context.Context, access recordAccess, revision int64, link Link) error {
	if access.admin {
		return nil
	}
	for _, endpoint := range []struct{ id, direction string }{{link.SourceID, recordLinkOutbound}, {link.TargetID, recordLinkInbound}} {
		record, err := findRecord(ctx, access.tx, access.actor.TenantID, access.projectID, endpoint.id)
		if err != nil {
			return err
		}
		port := SpacePlanDeliverableRelation{RelationID: link.RelationID, Direction: endpoint.direction}
		if err := requireDeliverablePublication(ctx, access, revision, record, func(config *SpacePlanDeliverables) bool {
			return slices.Contains(config.Relations, port)
		}); err != nil {
			return err
		}
	}
	return nil
}

func requireDeliverablePublication(ctx context.Context, access recordAccess, revision int64, record Record,
	matches func(*SpacePlanDeliverables) bool) error {
	if record.HasNodeFlow {
		flow, err := recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID)
		if err != nil {
			return err
		}
		if flow != nil && flow.NodeFlow != nil && slices.ContainsFunc(flow.NodeFlow.Nodes, func(node SpaceWorkflowNode) bool {
			return node.PlanDeliverables != nil && matches(node.PlanDeliverables)
		}) {
			return requireRecordSchedulePublication(ctx, access, record)
		}
	}
	if record.OwnerID == "" && !record.HasNodeFlow {
		return nil
	}
	release, err := loadAdoptedSpaceRelease(ctx, access.tx, access.actor.TenantID, access.projectID, revision)
	if err != nil || release == nil {
		return err
	}
	if slices.ContainsFunc(release.Configuration.Types, func(kind SpaceType) bool {
		return kind.ID == record.TypeID && kind.IsTask && kind.PlanDeliverables != nil && matches(kind.PlanDeliverables)
	}) {
		return requireRecordSchedulePublication(ctx, access, record)
	}
	return nil
}
