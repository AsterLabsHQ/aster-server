package store

import (
	"context"
	"database/sql"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/notificationkit"
)

type notificationActionTarget struct {
	projectID, recordID string
}

// MintMemberNotificationActionsForStore binds repo's workitem pipeline onto
// MintMemberNotificationActionsTx so live node-flow projection runs through domain/workitem.
func MintMemberNotificationActionsForStore(repo *Store) func(ctx context.Context, tx *sql.Tx, subject authz.Subject,
	candidates []notificationkit.NodeActionCandidate, expires time.Time,
) (map[string][]NotificationAction, error) {
	return func(ctx context.Context, tx *sql.Tx, subject authz.Subject,
		candidates []notificationkit.NodeActionCandidate, expires time.Time,
	) (map[string][]NotificationAction, error) {
		if repo != nil {
			ctx = repo.withWorkItemWriter(ctx)
		}
		return MintMemberNotificationActionsTx(ctx, tx, subject, candidates, expires)
	}
}

// MintMemberNotificationActionsTx evaluates the live work-item node flow and
// signs exactly the operations the existing work-item intent validator accepts.
func MintMemberNotificationActionsTx(ctx context.Context, tx *sql.Tx, subject authz.Subject,
	candidates []notificationkit.NodeActionCandidate, expires time.Time,
) (map[string][]NotificationAction, error) {
	actor := Principal{TenantID: subject.TenantID(), MemberID: subject.MemberID()}
	accesses := make(map[string]recordAccess)
	flows := make(map[notificationActionTarget]RecordNodeFlow)
	result := make(map[string][]NotificationAction, len(candidates))
	for _, candidate := range candidates {
		target := notificationActionTarget{projectID: candidate.ProjectID, recordID: candidate.RecordID}
		flow, loaded := flows[target]
		if !loaded {
			access, exists := accesses[candidate.ProjectID]
			if !exists {
				access = newRecordAccess(tx, actor, candidate.ProjectID)
				access.admin, access.projectEditor = candidate.Role == "admin", candidate.Role == "editor"
				accesses[candidate.ProjectID] = access
			}
			var err error
			flow, err = loadNotificationActionFlow(ctx, access, candidate.RecordID)
			if err != nil {
				return nil, err
			}
			flows[target] = flow
		}
		legacy := notificationActionCandidate{
			id: candidate.NotificationID, nodeID: candidate.NodeID, attempt: candidate.Attempt, seed: candidate.Seed,
			record: target,
		}
		actions, err := legacy.actions(actor, flow, expires)
		if err != nil {
			return nil, err
		}
		if len(actions) != 0 {
			result[candidate.NotificationID] = actions
		}
	}
	return result, nil
}
