package definition

type PermissionGroupUsageQuery struct {
	SourceKind string
	Limit      int
	Cursor     string
}

type PermissionGroupUsagePage struct {
	GroupID    string                       `json:"groupId"`
	Active     bool                         `json:"active"`
	Items      []PermissionGroupUsageSource `json:"items"`
	NextCursor string                       `json:"nextCursor,omitempty"`
}

type PermissionGroupUsageSource struct {
	Kind       string                          `json:"kind"`
	ID         string                          `json:"id"`
	Name       string                          `json:"name"`
	State      string                          `json:"state"`
	Revision   int64                           `json:"revision"`
	References []PermissionGroupUsageReference `json:"references"`
}
