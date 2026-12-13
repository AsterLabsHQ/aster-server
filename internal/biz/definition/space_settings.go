package definition

type SpaceSettings struct {
	SpaceID       string `json:"spaceId"`
	Name          string `json:"name"`
	IconKey       string `json:"iconKey"`
	BaseTimeZone  string `json:"baseTimeZone"`
	ShowLateNodes bool   `json:"showLateNodes"`
	Revision      int64  `json:"revision"`
}

type UpdateSpaceSettingsInput struct {
	Name             string `json:"name"`
	IconKey          string `json:"iconKey"`
	BaseTimeZone     string `json:"baseTimeZone"`
	ShowLateNodes    bool   `json:"showLateNodes"`
	ExpectedRevision int64  `json:"expectedRevision"`
}
