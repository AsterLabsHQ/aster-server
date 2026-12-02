package store

import (
	"encoding/base64"
	"encoding/json"
)

const maxPanoramaWorkloadTimelineCursorBytes = 512

type panoramaWorkloadTimelineCursor struct {
	Version int    `json:"v"`
	Scope   string `json:"scope"`
	State   string `json:"state"`
	Offset  int    `json:"offset"`
}

func encodePanoramaWorkloadTimelineCursor(scope, state string, offset int) (string, error) {
	raw, err := json.Marshal(panoramaWorkloadTimelineCursor{Version: 2, Scope: scope, State: state, Offset: offset})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodePanoramaWorkloadTimelineCursor(cursor, scope string) (panoramaWorkloadTimelineCursor, error) {
	if cursor == "" {
		return panoramaWorkloadTimelineCursor{}, nil
	}
	if len(cursor) > maxPanoramaWorkloadTimelineCursorBytes {
		return panoramaWorkloadTimelineCursor{}, invalidPanoramaWorkloadTimelineCursor()
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	var position panoramaWorkloadTimelineCursor
	if err != nil || json.Unmarshal(raw, &position) != nil || position.Version != 2 || position.Scope != scope ||
		position.Offset < 1 || position.Offset >= maxPanoramaMetricObjects {
		return panoramaWorkloadTimelineCursor{}, invalidPanoramaWorkloadTimelineCursor()
	}
	digest, err := base64.RawURLEncoding.Strict().DecodeString(position.State)
	if err != nil || len(digest) != 32 {
		return panoramaWorkloadTimelineCursor{}, invalidPanoramaWorkloadTimelineCursor()
	}
	return position, nil
}

func invalidPanoramaWorkloadTimelineCursor() error {
	return invalid("invalid_cursor", "工作量时间表分页标识无效或不属于此查询")
}

func stalePanoramaWorkloadTimelineCursor() error {
	return conflict("stale_query_cursor", "工作量时间表或可访问的数据已更新，请从首屏重新加载")
}
