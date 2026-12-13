package search

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

// Repo defines the search operations.
type Repo interface {
	RecordRecentSearchItem(ctx context.Context, subject authz.Subject, ref RecentSearchItemRef) error
}
