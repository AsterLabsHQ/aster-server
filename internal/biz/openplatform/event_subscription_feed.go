package openplatform

type EventFeedQuery struct {
	Cursor string
	Limit  int
}

type EventFeedPage struct {
	Items      []SubscriptionEvent `json:"items"`
	NextCursor string              `json:"nextCursor"`
	HasMore    bool                `json:"hasMore"`
}

type EventCheckpoint struct {
	Cursor string `json:"cursor"`
}
