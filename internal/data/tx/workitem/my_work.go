package workitem

import (
	"context"
	"database/sql"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// Keep the planning and full-record reads in their existing authorization boundary.
type MyWorkAccess struct {
	NodeDates func(context.Context, []MyWorkNodeKey) (map[MyWorkNodeKey]string, error)
	Records   func(context.Context, []workitemmodel.MyWorkItem) error
}

type MyWorkNodeKey struct {
	ProjectID string
	RecordID  string
	NodeID    string
}

type MyWorkAccessReader func(*sql.Tx, workitemmodel.Actor) MyWorkAccess

// External audiences require a direct administrator even on an older pinned flow.
const NodeRequiresAdministratorSQL = `EXISTS (
	SELECT 1 FROM jsonb_array_elements(kind.visibility_rules) rules(rule)
	WHERE jsonb_array_length(COALESCE(rules.rule->'managersOf','[]'::jsonb))>0
		OR jsonb_array_length(COALESCE(rules.rule->'relatedParticipants','[]'::jsonb))>0)`
