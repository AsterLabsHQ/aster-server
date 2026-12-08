package store

import (
	"ones.local/backend/internal/viewskit"
)

type (
	RecordPageQuery     = viewskit.RecordPageQuery
	ViewRecycleBinEntry = viewskit.ViewRecycleBinEntry
	ViewRecycleBinPage  = viewskit.ViewRecycleBinPage
)

func recordPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}
