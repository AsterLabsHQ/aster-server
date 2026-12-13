package definition

type PermissionGroupUsageReference struct {
	TypeID     string `json:"typeId,omitempty"`
	TypeName   string `json:"typeName,omitempty"`
	TargetKind string `json:"targetKind"`
	TargetID   string `json:"targetId"`
	TargetName string `json:"targetName"`
	Permission string `json:"permission"`
}
