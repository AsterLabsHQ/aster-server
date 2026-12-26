package importexport

import (
	"io"
	"time"
)

type CreateRecordImportInput struct {
	TypeID       string
	Mode         string
	SourceFormat string
	FileFormat   string
	FileName     string
	Content      io.Reader
}

type RecordImportColumnMappingInput struct {
	Index   int    `json:"index"`
	Target  string `json:"target,omitempty"`
	Ignored bool   `json:"ignored,omitempty"`
}

type UpdateRecordImportMappingInput struct {
	ExpectedMappingRevision *int64                           `json:"expectedMappingRevision,omitempty"`
	Columns                 []RecordImportColumnMappingInput `json:"columns"`
}

type RecordImportRowError struct {
	RowNumber int    `json:"rowNumber"`
	Column    string `json:"column,omitempty"`
	Code      string `json:"code"`
	Message   string `json:"message"`
}

type RecordImportSession struct {
	ID                     string               `json:"id"`
	ProjectID              string               `json:"projectId"`
	TypeID                 string               `json:"typeId"`
	Mode                   string               `json:"mode,omitempty"`
	SourceFormat           string               `json:"sourceFormat"`
	FileFormat             string               `json:"fileFormat"`
	Date1904               bool                 `json:"-"`
	FileName               string               `json:"fileName"`
	HeaderMode             string               `json:"headerMode"`
	HeaderRows             int                  `json:"headerRows"`
	Columns                []RecordImportColumn `json:"columns"`
	MappingRevision        int64                `json:"mappingRevision"`
	Status                 string               `json:"status"`
	TotalRows              int                  `json:"totalRows"`
	ValidRows              int                  `json:"validRows"`
	ErrorRows              int                  `json:"errorRows"`
	CreatedRows            int                  `json:"createdRows"`
	UpdatedRows            int                  `json:"updatedRows,omitempty"`
	UnchangedRows          int                  `json:"unchangedRows,omitempty"`
	FailedRows             int                  `json:"failedRows"`
	SkippedRows            int                  `json:"skippedRows"`
	PreviewHash            string               `json:"previewHash,omitempty"`
	PreviewConfigRevision  *int64               `json:"previewConfigRevision,omitempty"`
	PreviewMappingRevision *int64               `json:"previewMappingRevision,omitempty"`
	PreviewedAt            *time.Time           `json:"previewedAt,omitempty"`
	QueuedAt               *time.Time           `json:"queuedAt,omitempty"`
	StartedAt              *time.Time           `json:"startedAt,omitempty"`
	FinishedAt             *time.Time           `json:"finishedAt,omitempty"`
	CanceledAt             *time.Time           `json:"canceledAt,omitempty"`
	ErrorCode              string               `json:"errorCode,omitempty"`
	CreatedAt              time.Time            `json:"createdAt"`
	UpdatedAt              time.Time            `json:"updatedAt"`
	ExpiresAt              time.Time            `json:"expiresAt"`
}

type RecordImportPreviewResult struct {
	ImportID        string                 `json:"importId"`
	ConfigRevision  int64                  `json:"configRevision"`
	MappingRevision int64                  `json:"mappingRevision"`
	TotalRows       int                    `json:"totalRows"`
	CreatableRows   int                    `json:"creatableRows"`
	UpdatableRows   int                    `json:"updatableRows,omitempty"`
	UnchangedRows   int                    `json:"unchangedRows,omitempty"`
	ErrorRows       int                    `json:"errorRows"`
	Columns         []RecordImportColumn   `json:"columns"`
	ColumnErrors    []RecordImportColumn   `json:"columnErrors"`
	RowErrors       []RecordImportRowError `json:"rowErrors"`
	PreviewHash     string                 `json:"previewHash,omitempty"`
}
