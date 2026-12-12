package definitioncontract

type Project struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	SpaceID           string `json:"spaceId"`
	TemplateID        string `json:"templateId,omitempty"`
	TemplateRevision  int64  `json:"templateRevision,omitempty"`
	LifecycleRevision int64  `json:"lifecycleRevision,omitempty"`
}
