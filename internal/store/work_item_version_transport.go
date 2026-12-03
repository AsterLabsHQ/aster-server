package store

// The core work item HTTP contract uses only the scoped revision.
type WorkItemSnapshot struct {
	Record
	Revision WorkItemRevision `json:"revision"`
}

type WorkItemQuerySnapshot struct {
	RecordQueryItem
	Revision WorkItemRevision `json:"revision"`
}

type WorkItemQueryPage struct {
	RecordQueryPage
	Items []WorkItemQuerySnapshot `json:"items"`
}

type UpdateWorkItemInput struct {
	UpdateRecordInput
	Revision WorkItemRevision `json:"revision"`
}

type CrossProjectWorkItemSnapshot struct {
	CrossProjectRecordQueryItem
	Revision WorkItemRevision `json:"revision"`
}

type CrossProjectWorkItemQueryPage struct {
	CrossProjectRecordQueryPage
	Items []CrossProjectWorkItemSnapshot `json:"items"`
}
