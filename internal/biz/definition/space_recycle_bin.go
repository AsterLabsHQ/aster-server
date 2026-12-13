package definition

import "time"

type RecordPageQuery struct {
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

type SpaceRecycleBinEntry struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	Revision          int64      `json:"revision"`
	DeletedAt         *time.Time `json:"deletedAt,omitempty"`
	DeletedByMemberID string     `json:"deletedByMemberId,omitempty"`
}

type SpaceRecycleBinPage struct {
	Items      []SpaceRecycleBinEntry `json:"items"`
	NextCursor string                 `json:"nextCursor,omitempty"`
}

type DeleteSpaceInput struct {
	Revision    int64  `json:"revision"`
	ConfirmName string `json:"confirmName"`
}
