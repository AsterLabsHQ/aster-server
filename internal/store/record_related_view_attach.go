package store

const MaxRelatedViewAttachTargets = 20

type RelatedViewAttachTarget struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}
