package model

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

func ValidCandidateSearch(value string) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= 200 && !strings.ContainsRune(value, 0)
}

type CursorPosition struct {
	Scope     string `json:"scope"`
	ProjectID string `json:"projectId,omitempty"`
	ID        string `json:"id"`
}

func DecodeCursor(value, scope string, forCandidates bool) (CursorPosition, error) {
	if value == "" {
		return CursorPosition{}, nil
	}
	invalidCursor := errs.Invalid("invalid_cursor", "跨空间关联分页标识无效")
	if len(value) > 1024 {
		return CursorPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
	if err != nil {
		return CursorPosition{}, invalidCursor
	}
	var position CursorPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope ||
		!ValidIdentifier(position.ID) ||
		(forCandidates && (!ValidIdentifier(position.ProjectID) || !platformid.IsValidUUIDv7(position.ID))) ||
		(!forCandidates && position.ProjectID != "") {
		return CursorPosition{}, invalidCursor
	}
	return position, nil
}

func EncodeCursor(scope, projectID, id string) string {
	raw, _ := json.Marshal(CursorPosition{Scope: scope, ProjectID: projectID, ID: id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func CursorChecksum(raw []byte) string {
	checksum := sha256.Sum256(raw)
	return base64.RawURLEncoding.EncodeToString(checksum[:])
}
