package store

import (
	"encoding/base64"
	"encoding/json"
	"time"
)

type ViewRecycleBinEntry struct {
	ID                string                       `json:"id"`
	Name              string                       `json:"name"`
	Visibility        string                       `json:"visibility"`
	Revision          ProjectViewLifecycleRevision `json:"revision"`
	DeletedAt         time.Time                    `json:"deletedAt"`
	DeletedByMemberID string                       `json:"deletedByMemberId,omitempty"`
	rowRevision       int64
}

type ViewRecycleBinPage struct {
	Items      []ViewRecycleBinEntry `json:"items"`
	NextCursor string                `json:"nextCursor,omitempty"`
}

type recycleBinPosition struct {
	Scope     string     `json:"scope"`
	DeletedAt *time.Time `json:"at"`
	ID        string     `json:"id"`
}

func recycleBinPagination(input RecordPageQuery, actor Principal, kind, containerID string) (int, recycleBinPosition, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return 0, recycleBinPosition{}, err
	}
	scopeBytes, err := json.Marshal([]string{actor.TenantID, actor.MemberID, kind, containerID})
	if err != nil {
		return 0, recycleBinPosition{}, err
	}
	scope := recordQueryChecksum(scopeBytes)
	if input.Cursor == "" {
		return limit, recycleBinPosition{Scope: scope}, nil
	}
	invalidCursor := invalid("invalid_cursor", "回收站分页标识无效")
	if len(input.Cursor) > 512 {
		return 0, recycleBinPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(input.Cursor)
	var position recycleBinPosition
	if err != nil || json.Unmarshal(raw, &position) != nil || position.Scope != scope || position.DeletedAt == nil ||
		position.DeletedAt.IsZero() || !configIdentifier.MatchString(position.ID) {
		return 0, recycleBinPosition{}, invalidCursor
	}
	return limit, position, nil
}

func recycleBinCursor(scope, id string, deletedAt time.Time) (string, error) {
	encoded, err := json.Marshal(recycleBinPosition{Scope: scope, DeletedAt: &deletedAt, ID: id})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func scanViewRecycleBinEntry(row scanner) (ViewRecycleBinEntry, error) {
	var entry ViewRecycleBinEntry
	err := row.Scan(&entry.ID, &entry.Name, &entry.Visibility, &entry.rowRevision, &entry.DeletedAt, &entry.DeletedByMemberID)
	entry.DeletedAt = entry.DeletedAt.UTC()
	return entry, err
}

func paginateViewRecycleBin(items []ViewRecycleBinEntry, limit int, scope string) (ViewRecycleBinPage, error) {
	page := ViewRecycleBinPage{Items: sliceOrEmpty(items)}
	if len(items) <= limit {
		return page, nil
	}
	page.Items = items[:limit]
	last := page.Items[limit-1]
	var err error
	page.NextCursor, err = recycleBinCursor(scope, last.ID, last.DeletedAt)
	return page, err
}
