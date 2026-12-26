// Package model defines the indexing inputs for
// search_documents mutations owned by the search domain.
package model

import "encoding/json"

// RecordTextInput names changed fields even when their values were cleared.
type RecordTextInput struct {
	ID           string
	TypeID       string
	Title        string
	Values       map[string]json.RawMessage
	TitleChanged bool
	FieldIDs     []string
}

// RecordCommentInput carries a work-item comment body and its files to index or clear in the
// caller's transaction. An empty comment removes the indexed comment fragment.
type RecordCommentInput struct {
	RecordID  string
	CommentID string
	Body      string
	FileNames []string
}
