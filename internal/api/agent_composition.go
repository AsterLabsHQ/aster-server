package api

import (
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/agent"
	"ones.local/backend/internal/domain/notification"
	platformdb "ones.local/backend/internal/platform/db"
)

// NewAgentService wires the same transactional inbox writer for HTTP and workers.
func NewAgentService(tx *platformdb.TxManager) *agent.Service {
	items := NewWorkItemService(tx, crossspacekit.Hooks{})
	return agent.NewService(tx).WithNotifications(notification.Writer()).WithToolReader(items).WithToolWriter(items)
}
