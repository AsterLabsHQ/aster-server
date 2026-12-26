package workitem

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

type SprintAccess struct {
	TenantID   string
	ProjectID  string
	MemberID   string
	Admin      bool
	Definition configmodel.ProjectDefinition
}

// SprintAccessReader checks visibility and loads the definition in the report snapshot.
type SprintAccessReader func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID, recordID string) (SprintAccess, error)
