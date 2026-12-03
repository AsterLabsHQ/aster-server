package store

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type recordQueryPosition struct {
	Version                       int                     `json:"v"`
	Scope                         string                  `json:"scope"`
	ConfigRevision                int64                   `json:"configRevision"`
	ViewRevision                  ProjectViewReadRevision `json:"viewRevision,omitempty"`
	BusinessLineDirectoryRevision *int64                  `json:"businessLineDirectoryRevision,omitempty"`
	ID                            string                  `json:"id"`
	At                            *time.Time              `json:"at,omitempty"`
	Title                         *string                 `json:"title,omitempty"`
}

func recordQueryFingerprint(actor Principal, projectID string, input RecordQueryInput) (string, error) {
	// Page size and authentication token rotation do not change the result set.
	input.Cursor, input.Limit = "", 0
	scope := struct {
		Identity [5]string
		Query    RecordQueryInput
	}{[5]string{actor.TenantID, projectID, actor.MemberID, actor.AppID, actor.InstallationID}, input}
	raw, err := json.Marshal(scope)
	if err != nil {
		return "", err
	}
	return recordQueryChecksum(raw), nil
}

func recordQueryRevisionFingerprint(scope string, configRevision int64, viewRevision ProjectViewReadRevision) string {
	raw := scope + ":" + strconv.FormatInt(configRevision, 10) + ":" + string(viewRevision)
	return recordQueryChecksum([]byte(raw))
}

func recordQueryChecksum(raw []byte) string {
	checksum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(checksum[:])
}

func (position recordQueryPosition) fingerprint(scope string) string {
	scope = recordQueryRevisionFingerprint(scope, position.ConfigRevision, position.ViewRevision)
	if position.BusinessLineDirectoryRevision != nil {
		scope = recordQueryChecksum([]byte(scope + ":" + strconv.FormatInt(*position.BusinessLineDirectoryRevision, 10)))
	}
	return scope
}

func encodeRecordQueryCursor(scope string, configRevision int64, viewRevision ProjectViewReadRevision, directoryRevision *int64, order recordQueryOrder, row recordQueryRow) (string, error) {
	position := recordQueryPosition{
		Version: 1, ConfigRevision: configRevision, ViewRevision: viewRevision, ID: row.ID,
		BusinessLineDirectoryRevision: directoryRevision,
	}
	position.Scope = position.fingerprint(scope)
	if order.title {
		position.Title = &row.titleKey
	} else {
		position.At = &row.CreatedAt
	}
	raw, err := json.Marshal(position)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func decodeRecordQueryCursor(cursor, scope string, configRevision int64, viewRevision ProjectViewReadRevision, directoryRevision *int64, order recordQueryOrder) (recordQueryPosition, error) {
	if cursor == "" {
		return recordQueryPosition{}, nil
	}
	badCursor := invalid("invalid_cursor", "工作项查询分页标识无效或不属于此查询")
	if len(cursor) > 4096 {
		return recordQueryPosition{}, badCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || !utf8.Valid(raw) {
		return recordQueryPosition{}, badCursor
	}
	var position recordQueryPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Version != 1 ||
		!ValidWorkItemID(position.ID) || position.ConfigRevision < 0 || (position.ViewRevision != "" && !ValidProjectViewReadRevision(position.ViewRevision)) ||
		(position.BusinessLineDirectoryRevision != nil && *position.BusinessLineDirectoryRevision < 0) ||
		position.Scope != position.fingerprint(scope) ||
		(position.At == nil) == (position.Title == nil) {
		return recordQueryPosition{}, badCursor
	}
	if position.ConfigRevision != configRevision || position.ViewRevision != viewRevision {
		return recordQueryPosition{}, conflict("stale_query_cursor", "项目配置或保存视图已更新，从查询首屏重新加载")
	}
	if (position.BusinessLineDirectoryRevision == nil) != (directoryRevision == nil) {
		return recordQueryPosition{}, badCursor
	}
	if directoryRevision != nil && *position.BusinessLineDirectoryRevision != *directoryRevision {
		return recordQueryPosition{}, conflict("stale_query_cursor", "业务线目录已更新，从查询首屏重新加载")
	}
	if order.title != (position.Title != nil) || (position.At != nil && position.At.IsZero()) ||
		(position.Title != nil && strings.ContainsRune(*position.Title, 0)) {
		return recordQueryPosition{}, badCursor
	}
	return position, nil
}
