package definition

type PermissionGroupHistoricalUsageQuery struct {
	ProjectID    string
	Limit        int
	Cursor       string
	IncludeAudit bool
}

type PermissionGroupHistoricalUsagePage struct {
	GroupID               string                               `json:"groupId"`
	Active                bool                                 `json:"active"`
	ProjectID             string                               `json:"projectId"`
	CurrentConfigRevision int64                                `json:"currentConfigRevision"`
	Items                 []PermissionGroupHistoricalReference `json:"items"`
	NextCursor            string                               `json:"nextCursor,omitempty"`
}

type PermissionGroupHistoricalReference struct {
	Kind                          string `json:"kind"`
	ConfigRevision                int64  `json:"configRevision"`
	TypeID                        string `json:"typeId"`
	FieldID                       string `json:"fieldId"`
	FieldName                     string `json:"fieldName"`
	WorkflowID                    string `json:"workflowId,omitempty"`
	FormID                        string `json:"formId,omitempty"`
	FormName                      string `json:"formName,omitempty"`
	Permission                    string `json:"permission"`
	ActiveRecordCount             int64  `json:"activeRecordCount"`
	ArchivedRecordCount           int64  `json:"archivedRecordCount"`
	ActivePinnedFormRecordCount   int64  `json:"activePinnedFormRecordCount,omitempty"`
	ArchivedPinnedFormRecordCount int64  `json:"archivedPinnedFormRecordCount,omitempty"`
}
