package workitem

import (
	"context"
	"database/sql"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// NewCardReader evaluates both projections against the same authorized records.
// Only the public capability and transition requests have separate request limits.
func NewCardReader(gates workitemtx.TransitionGateReader) workitemtx.CardReader {
	return func(ctx context.Context, tx *sql.Tx, scope workitemtx.CardScope, ids []string) (map[string]workitemtx.CardActions, error) {
		access := newRecordAccess(tx, workitembiz.Actor{Subject: scope.Subject}, scope.ProjectID)
		access.admin, access.projectEditor = scope.Admin, scope.Editor
		*access.groupAccess = scope.GroupIDs
		access, err := access.loadRecordFacts(ctx, ids, authzsql.Active, factRequest{revisions: scope.Revisions, capabilities: true, targets: true, transitions: gates})
		if err != nil {
			return nil, err
		}
		check := recordCapabilityCheck{access: access, configRevision: scope.ConfigRevision, canEdit: access.admin || access.projectEditor}
		reader := access.targetReader()
		result := make(map[string]workitemtx.CardActions, len(ids))
		for _, id := range ids {
			capabilities, err := check.item(ctx, id)
			if err != nil {
				return nil, err
			}
			targets, err := reader.transitionItem(ctx, access, scope.ConfigRevision, id)
			if err != nil {
				return nil, err
			}
			result[id] = workitemtx.CardActions{Capabilities: capabilities, TransitionTargets: targets}
		}
		return result, nil
	}
}

// Only the read hooks participate in target simulations. No writer is
// attached to this service, even for a board opened by an administrator.
func (access recordAccess) targetReader() *Service {
	reader := &Service{}
	reader.planningHooks.PlanDeliverableAndSchedule = reader.transitionChecks(access)
	return reader
}

func (s *Service) transitionChecks(access recordAccess) workitemtx.PlanDeliverableAndScheduleHooks {
	if access.facts != nil && access.facts.planning != nil {
		return *access.facts.planning
	}
	return s.planningHooks.PlanDeliverableAndSchedule
}
