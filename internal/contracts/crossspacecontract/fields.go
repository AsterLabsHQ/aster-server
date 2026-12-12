package crossspacecontract

// CrossSpaceFieldValue identifies the work item selected for a cross-space field.
type CrossSpaceFieldValue struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}
