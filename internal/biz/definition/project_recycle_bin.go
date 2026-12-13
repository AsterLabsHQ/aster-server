package definition

import "time"

type ProjectRecycleBinEntry struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	SpaceID           string     `json:"spaceId"`
	Revision          int64      `json:"revision"`
	DeletedAt         *time.Time `json:"deletedAt,omitempty"`
	DeletedByMemberID string     `json:"deletedByMemberId,omitempty"`
}

type ProjectRecycleBinPage struct {
	Items      []ProjectRecycleBinEntry `json:"items"`
	NextCursor string                   `json:"nextCursor,omitempty"`
}
