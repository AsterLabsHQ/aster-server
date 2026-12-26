package workitem

import (
	"context"
	"database/sql"

	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// Admission and execution must recheck the preview under the project lock.
type HandoverReader func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string,
	input workitemmodel.MemberHandoverInput, ids []string,
) (*workitemquery.MemberHandoverPlan, error)
