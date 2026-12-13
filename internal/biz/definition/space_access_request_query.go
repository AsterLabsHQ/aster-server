package definition

type SpaceAccessRequestQuery struct {
	View   string
	Status string
	Limit  int
	Cursor string
}

type SpaceAccessRequestPage struct {
	Items      []SpaceAccessRequest `json:"items"`
	NextCursor string               `json:"nextCursor,omitempty"`
}
