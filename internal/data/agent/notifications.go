package agent

import (
	"context"
	"database/sql"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
)

// Only call for a new question or a terminal transition. Resuming an
// unanswered question must not create a second notification.
func (s *Service) notifyRunTx(ctx context.Context, tx *sql.Tx, tenant string, r agentbiz.Run) error {
	write := s.notifications.NotifyAgentRun
	if write == nil {
		return nil
	}
	seq := r.LastSeq
	switch r.Status {
	case "waiting_input":
		seq-- // the question immediately precedes the state activity
	case "completed", "failed":
	default:
		return nil
	}
	return write(ctx, tx, tenant, r.ProjectID, r.ID, seq, r.Status)
}
