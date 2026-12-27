package planning

import (
	"context"
	"database/sql"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

type publicationFacts struct {
	*workitemtx.PublicationSelection
	denied    map[string]bool
	deadlines map[string]string
}

func (s *Service) publications(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string, admin, writing bool, selection *workitemtx.PublicationSelection) (workitemtx.PublicationChecks, error) {
	access := s.hookAccess(planningtx.WithWriter(ctx, s.Writer()), tx, actor, projectID, admin, writing)
	if selection != nil {
		var ids []string
		for id, record := range selection.Records {
			if record.OwnerID != "" {
				ids = append(ids, id)
			}
		}
		denied, err := access.readPublicationAncestors(ctx, ids)
		if err != nil {
			return nil, err
		}
		deadlines, err := access.readMilestoneDeadlines(ctx, ids)
		if err != nil {
			return nil, err
		}
		access.publications = &publicationFacts{PublicationSelection: selection, denied: denied, deadlines: deadlines}
	}
	return access, nil
}

func (access planAccess) RequireFields(ctx context.Context, revision int64, record workitemmodel.Record, fields []string) error {
	return requireDeliverableFieldPublication(ctx, access, revision, record, fields)
}

func (access planAccess) RequireSchedule(ctx context.Context, record workitemmodel.Record) error {
	return requireRecordSchedulePublication(ctx, access, record)
}

func (access planAccess) ValidateDue(ctx context.Context, record workitemmodel.Record, due string) error {
	if record.OwnerID == "" {
		return nil
	}
	return validateRecordMilestoneTaskDue(ctx, access, record.ID, due)
}

func (access planAccess) RequireLink(ctx context.Context, revision int64, link workitemmodel.Link) error {
	return requireDeliverableLinkPublication(ctx, access, revision, link)
}

func (access planAccess) publicationFlow(ctx context.Context, id string) (*workitemmodel.RecordFlowSnapshot, error) {
	if access.publications != nil {
		flow, found := access.publications.Flows[id]
		if !found {
			return nil, sql.ErrNoRows
		}
		return &flow, nil
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return nil, err
	}
	return reader.RecordNodeFlowTx(ctx, access.tx, access.tenantID(), access.projectID, id)
}

func requireDeliverableFieldPublication(ctx context.Context, access planAccess, revision int64, record workitemmodel.Record, fields []string) error {
	if access.admin || len(fields) == 0 {
		return nil
	}
	return requireDeliverablePublication(ctx, access, revision, record, func(config *configmodel.ProjectPlanDeliverables) bool {
		return slices.ContainsFunc(config.FieldIDs, func(id string) bool { return slices.Contains(fields, id) })
	})
}

func requireDeliverableLinkPublication(ctx context.Context, access planAccess, revision int64, link workitemmodel.Link) error {
	if access.admin {
		return nil
	}
	for _, endpoint := range []struct{ id, direction string }{{link.SourceID, "outbound"}, {link.TargetID, "inbound"}} {
		var record workitemmodel.Record
		if access.publications != nil {
			var ok bool
			record, ok = access.publications.Records[endpoint.id]
			if !ok {
				return sql.ErrNoRows
			}
		} else {
			var err error
			record, err = findRecord(ctx, access.tx, access.tenantID(), access.projectID, endpoint.id)
			if err != nil {
				return err
			}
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

func requireDeliverablePublication(ctx context.Context, access planAccess, revision int64, record workitemmodel.Record,
	matches func(*configmodel.ProjectPlanDeliverables) bool) error {
	if record.HasNodeFlow {
		flow, err := access.publicationFlow(ctx, record.ID)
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
	var definition configmodel.ProjectDefinition
	if access.publications != nil {
		definition = access.publications.Definition
	} else {
		var err error
		definition, err = loadProjectDefinitionSnapshot(ctx, access.tx, access.tenantID(), access.projectID, revision)
		if err != nil {
			return err
		}
	}
	if slices.ContainsFunc(definition.Types, func(kind configmodel.ProjectWorkItemType) bool {
		return kind.ID == record.TypeID && kind.IsTask && kind.PlanDeliverables != nil && matches(kind.PlanDeliverables)
	}) {
		return requireRecordSchedulePublication(ctx, access, record)
	}
	return nil
}
