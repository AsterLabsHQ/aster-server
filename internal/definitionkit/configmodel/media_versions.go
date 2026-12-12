package configmodel

// MediaVersions is the projection of the system field. The caller can resolve
// a thumbnail by POSTing the name and runId to Path under current permissions.
type MediaVersions struct {
	Current CurrentMediaVersion `json:"current"`
}

type CurrentMediaVersion struct {
	Kind        string          `json:"kind"`
	RecordID    string          `json:"recordId"`
	VersionID   string          `json:"versionId"`
	VersionNo   int64           `json:"versionNo"`
	RunID       string          `json:"runId"`
	State       string          `json:"state"`
	FailureCode string          `json:"failureCode,omitempty"`
	Thumbnail   *MediaThumbnail `json:"thumbnail,omitempty"`
}

type MediaThumbnail struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	RunID string `json:"runId"`
}
