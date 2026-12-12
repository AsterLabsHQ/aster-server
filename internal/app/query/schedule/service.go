package schedule

import (
	"context"
	"database/sql"

	queryviews "ones.local/backend/internal/app/query/views"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

// Service provides read-only project view schedule (Gantt) queries.
type Service struct {
	tx *platformdb.TxManager
}

// NewService constructs a schedule read-only query service backed by tx.
func NewService(tx *platformdb.TxManager) *Service {
	return &Service{tx: tx}
}

type readAccess struct {
	tx            *sql.Tx
	caller        queryviews.Caller
	projectID     string
	admin         bool
	projectEditor bool
}

func (access readAccess) tenantID() string {
	return access.caller.Subject.TenantID()
}

func (access readAccess) memberID() string {
	if access.caller.Subject.Kind() != authz.Member {
		return ""
	}
	return access.caller.Subject.MemberID()
}

func (access readAccess) isApplication() bool {
	return access.caller.Subject.Kind() == authz.Installation
}

// QueryProjectViewSchedule executes a read-only Gantt schedule query against a
// schedule-enabled list or tree saved view inside one REPEATABLE READ snapshot.
func (s *Service) QueryProjectViewSchedule(
	ctx context.Context,
	caller queryviews.Caller,
	projectID, viewID string,
	input Query,
) (Page, error) {
	if s == nil || s.tx == nil {
		return Page{}, platformdb.ErrNilDB
	}
	if err := ValidateWindow(input.StartDate, input.EndDate); err != nil {
		return Page{}, err
	}
	if !configIdentifier.MatchString(viewID) {
		return Page{}, errs.Invalid("invalid_view_id", "请选择有效的视图")
	}
	var page Page
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		base, viewAccess, err := queryviews.QueryScheduleBaseRowsTx(
			ctx, tx, caller, projectID, viewID, input.StartDate, input.EndDate, input.TreeQuery,
		)
		if err != nil {
			return err
		}
		page = Page{
			TreePage:      base,
			Bars:          []Bar{},
			PeerBars:      []Bar{},
			Dependencies:  []Dependency{},
			CriticalPaths: []CriticalPath{},
		}
		access := readAccess{
			tx:            tx,
			caller:        caller,
			projectID:     viewAccess.ProjectID,
			admin:         viewAccess.Admin,
			projectEditor: viewAccess.ProjectEditor,
		}
		return populateScheduleView(ctx, access, viewAccess.Settings, input, &page)
	})
	if err != nil {
		return Page{}, err
	}
	return page, nil
}
