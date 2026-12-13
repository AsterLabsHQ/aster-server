package importexport

import "context"

// Repo defines the import and export operations.
type Repo interface {
	RecordImportTemplate(context.Context, Actor, string, string, string) (RecordImportTemplateResult, error)
	CreateRecordImport(context.Context, Actor, string, CreateRecordImportInput) (RecordImportSession, error)
	RecordImport(context.Context, Actor, string, string) (RecordImportSession, error)
	UpdateRecordImportMapping(context.Context, Actor, string, string, UpdateRecordImportMappingInput) (RecordImportSession, error)
	PreviewRecordImport(context.Context, Actor, string, string) (RecordImportPreviewResult, error)
	ApplyRecordImport(context.Context, Actor, string, string, ApplyRecordImportInput) (RecordImportSession, error)
	CancelRecordImport(context.Context, Actor, string, string) (RecordImportSession, error)
	RecordImportErrors(context.Context, Actor, string, string, string) (RecordImportTemplateResult, error)
}
