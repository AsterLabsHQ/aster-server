package definitioncontract

type Space struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Role              string `json:"role"`
	IconKey           string `json:"iconKey,omitempty"`
	LifecycleRevision int64  `json:"lifecycleRevision,omitempty"`
}
