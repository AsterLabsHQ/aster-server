package importexport

type ApplyRecordImportInput struct {
	PreviewHash    string `json:"previewHash"`
	IdempotencyKey string `json:"-"`
}
