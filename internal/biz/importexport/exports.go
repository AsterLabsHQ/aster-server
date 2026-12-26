package importexport

import (
	"context"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
)

const (
	RecordExportQueued   = "queued"
	RecordExportRunning  = "running"
	RecordExportReady    = "ready"
	RecordExportFailed   = "failed"
	RecordExportCanceled = "canceled"

	// RecordExportTimeout bounds one attempt to write a file.
	RecordExportTimeout = 10 * time.Minute
)

// RecordExport is a background export as its owner sees it.
type RecordExport struct {
	ID           string     `json:"id"`
	Status       string     `json:"status"`
	Format       string     `json:"format"`
	ExportedRows int        `json:"exportedRows"`
	TotalRows    *int       `json:"totalRows,omitempty"`
	SizeBytes    *int64     `json:"sizeBytes,omitempty"`
	ErrorCode    string     `json:"errorCode,omitempty"`
	ErrorMessage string     `json:"errorMessage,omitempty"`
	CreatedAt    time.Time  `json:"createdAt"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty"`
	ExpiresAt    time.Time  `json:"expiresAt"`
}

type RecordExportList struct {
	Items []RecordExport `json:"items"`
}

// RecordExportDownload is a signed address of a finished file.
type RecordExportDownload struct {
	FileName  string                  `json:"fileName"`
	SizeBytes int64                   `json:"sizeBytes"`
	SHA256    string                  `json:"sha256"`
	Download  filestore.SignedRequest `json:"download"`
}

// ExportRepo runs exports in the background. Every member sees only the
// exports that they created.
type ExportRepo interface {
	CreateRecordExport(context.Context, Actor, string, workitemquery.RecordExportInput) (RecordExport, error)
	RecordExports(context.Context, Actor, string) (RecordExportList, error)
	RecordExport(context.Context, Actor, string, string) (RecordExport, error)
	CancelRecordExport(context.Context, Actor, string, string) (RecordExport, error)
	DownloadRecordExport(context.Context, Actor, string, string) (RecordExportDownload, error)
}
