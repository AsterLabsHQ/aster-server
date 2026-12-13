package schedule

import (
	"context"

	viewsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/views"
)

// Reader defines read-only schedule queries.
type Reader interface {
	QueryProjectViewSchedule(ctx context.Context, caller viewsquery.Caller, projectID, viewID string, input Query) (Page, error)
}
