package definition

type ProjectPermissionPreviewInput struct {
	MemberID string `json:"memberId"`
	TypeID   string `json:"typeId"`
	RecordID string `json:"recordId,omitempty"`
}

type ProjectPermissionPreview struct {
	ConfigRevision int64                           `json:"configRevision"`
	MemberID       string                          `json:"memberId"`
	ProjectRole    string                          `json:"projectRole,omitempty"`
	TypeID         string                          `json:"typeId"`
	RecordID       string                          `json:"recordId,omitempty"`
	Modules        []ProjectPermissionModule       `json:"modules"`
	Create         ProjectPermissionDecision       `json:"create"`
	Record         *ProjectRecordPermissionPreview `json:"record,omitempty"`
}

type ProjectPermissionModule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Visible bool   `json:"visible"`
	Reason  string `json:"reason,omitempty"`
}

type ProjectPermissionDecision struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

type ProjectRecordPermissionPreview struct {
	Read         ProjectPermissionDecision `json:"read"`
	Update       ProjectPermissionDecision `json:"update"`
	BatchUpdate  ProjectPermissionDecision `json:"batchUpdate"`
	Export       ProjectPermissionDecision `json:"export"`
	TeamWorkTime ProjectPermissionDecision `json:"teamWorkTime"`
	TeamWorkload ProjectPermissionDecision `json:"teamWorkload"`
	Transition   ProjectPermissionDecision `json:"transition"`
	Archive      ProjectPermissionDecision `json:"archive"`
	Restore      ProjectPermissionDecision `json:"restore"`
	Delete       ProjectPermissionDecision `json:"delete"`
	Fields       []ProjectPermissionField  `json:"fields"`
}

type ProjectPermissionField struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Readable    bool   `json:"readable"`
	Writable    bool   `json:"writable"`
	ReadReason  string `json:"readReason,omitempty"`
	WriteReason string `json:"writeReason,omitempty"`
}
