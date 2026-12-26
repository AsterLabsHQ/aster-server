package importexport

const (
	MaxRecordImportBytes        = 10 << 20
	MaxRecordImportRows         = 5000
	MaxRecordImportColumns      = 200
	RecordImportFormatCSV       = "csv"
	RecordImportFormatXLSX      = "xlsx"
	RecordImportSourceOnes      = "ones"
	RecordImportModeCreate      = "create"
	RecordImportModeUpdate      = "update"
	RecordImportContentTypeCSV  = "text/csv; charset=utf-8"
	RecordImportContentTypeXLSX = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"

	ImportColTitle              = "__title"
	ImportColParent             = "__parent"
	ImportColAssignees          = "__assignees"
	ImportColSchedule           = "__schedule"
	ImportColError              = "__import_error"
	ImportColID                 = "__id"
	ImportColCode               = "__code"
	ImportColType               = "__type"
	ImportColStatus             = "__status"
	ImportRelationPrefix        = "__relation."
	ImportRelationReversePrefix = "__relation_reverse."
	ImportCrossSpacePrefix      = "__cross_space."
)

type RecordImportColumn struct {
	Index          int    `json:"index"`
	RawHeader      string `json:"rawHeader"`
	LabelHeader    string `json:"labelHeader,omitempty"`
	Target         string `json:"target,omitempty"`
	TargetName     string `json:"targetName,omitempty"`
	TargetKind     string `json:"targetKind,omitempty"`
	Ignored        bool   `json:"ignored,omitempty"`
	Status         string `json:"status"`
	WarningCode    string `json:"warningCode,omitempty"`
	WarningMessage string `json:"warningMessage,omitempty"`
	ErrorCode      string `json:"errorCode,omitempty"`
	ErrorMessage   string `json:"errorMessage,omitempty"`
}

type RecordImportTemplateColumn struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Required bool     `json:"required,omitempty"`
	Options  []Option `json:"options,omitempty"`
}

type RecordImportTemplateResult struct {
	Content     []byte
	ContentType string
	Filename    string
	Columns     []RecordImportTemplateColumn
}

func ValidRecordImportID(id string) bool {
	return ValidWorkItemID(id)
}
