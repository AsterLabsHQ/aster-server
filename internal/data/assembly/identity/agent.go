package identity

import (
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
)

// NewAgentService wires the same transactional inbox writer for HTTP and workers.
func NewAgentService(tx *platformdb.TxManager) *agent.Service {
	return agent.NewService(tx).WithNotifications(notification.AgentWriter())
}
