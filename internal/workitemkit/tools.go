package workitemkit

import "encoding/json"

// ToolReadInput deliberately has no tenant, project, or actor selectors.
// The executing Run determines all three.
type ToolReadInput struct {
	Tool, RecordID, Query, Cursor string
	Fields                        []string
	Limit                         int
}

type ToolReadResult struct {
	Record     *ToolRecord   `json:"record,omitempty"`
	Records    []ToolRecord  `json:"records,omitempty"`
	Comments   []ToolComment `json:"comments,omitempty"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

type ToolRecord struct {
	RecordID         string                     `json:"recordId"`
	DisplayCode      string                     `json:"displayCode"`
	TypeID           string                     `json:"typeId"`
	Title            string                     `json:"title"`
	Status           string                     `json:"status"`
	WorkItemRevision string                     `json:"workItemRevision,omitempty"`
	HeaderRevision   int64                      `json:"-"`
	Values           map[string]json.RawMessage `json:"values,omitempty"`
}

type ToolComment struct {
	CommentID string `json:"commentId"`
	Body      string `json:"body"`
	Revision  int64  `json:"revision"`
}
