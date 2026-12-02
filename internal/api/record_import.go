package api

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

const (
	maxImportMultipartOverhead = 1 << 20
	maxImportFormFieldBytes    = 1024
)

func (s service) recordImportTemplate(ctx kratoshttp.Context, actor store.Principal) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	params, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, values := range params {
		switch key {
		case "typeId", "format":
			if len(values) > 1 {
				return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply a single value for "+key)
			}
		default:
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown import template query parameter")
		}
	}
	typeID := params.Get("typeId")
	if !validIdentifier(typeID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid work item typeId")
	}
	format := params.Get("format")
	if format != "" && format != store.RecordImportFormatCSV && format != store.RecordImportFormatXLSX {
		return writeError(ctx, http.StatusBadRequest, "invalid_import_format", "format must be xlsx or csv")
	}
	result, err := s.storage.RecordImportTemplate(ctx, actor, projectID, typeID, format)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return writeExportAttachment(ctx, result.Content, result.ContentType, result.Filename, "", 0)
}

func (s service) createRecordImport(ctx kratoshttp.Context, actor store.Principal) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	request := ctx.Request()
	mediaType, params, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return writeError(ctx, http.StatusUnsupportedMediaType, "unsupported_media_type", "send a multipart/form-data body")
	}
	const bodyLimit = store.MaxRecordImportBytes + maxImportMultipartOverhead
	if request.ContentLength > bodyLimit {
		return writeError(ctx, http.StatusRequestEntityTooLarge, "import_file_too_large", "导入文件超过 10 MB 上限，请拆分后重试")
	}
	limited := limitRequestBody(ctx, bodyLimit)
	defer limited.Close()

	reader := multipart.NewReader(limited, params["boundary"])
	var typeID, format, partFormat, sourceFormat, fileName string
	var seenTypeID, seenFormat, seenSourceFormat, seenFile bool
	var tempFile *os.File
	defer func() {
		if tempFile != nil {
			name := tempFile.Name()
			_ = tempFile.Close()
			_ = os.Remove(name)
		}
	}()

	readSmallField := func(part *multipart.Part) (string, error) {
		raw, err := io.ReadAll(io.LimitReader(part, maxImportFormFieldBytes+1))
		if err != nil {
			return "", err
		}
		if len(raw) > maxImportFormFieldBytes {
			return "", errors.New("form field too large")
		}
		return strings.TrimSpace(string(raw)), nil
	}

	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return writeError(ctx, http.StatusRequestEntityTooLarge, "import_file_too_large", "导入文件超过 10 MB 上限，请拆分后重试")
			}
			return writeError(ctx, http.StatusBadRequest, "invalid_multipart", "could not read multipart form data")
		}
		name := part.FormName()
		switch name {
		case "typeId":
			if seenTypeID {
				_ = part.Close()
				return writeError(ctx, http.StatusBadRequest, "invalid_multipart", "supply a single typeId field")
			}
			val, readErr := readSmallField(part)
			_ = part.Close()
			if readErr != nil {
				return writeError(ctx, http.StatusBadRequest, "invalid_multipart", "invalid typeId form field")
			}
			typeID, seenTypeID = val, true
		case "format":
			if seenFormat {
				_ = part.Close()
				return writeError(ctx, http.StatusBadRequest, "invalid_multipart", "supply a single format field")
			}
			val, readErr := readSmallField(part)
			_ = part.Close()
			if readErr != nil {
				return writeError(ctx, http.StatusBadRequest, "invalid_multipart", "invalid format form field")
			}
			format, seenFormat = val, true
		case "sourceFormat":
			if seenSourceFormat {
				_ = part.Close()
				return writeError(ctx, http.StatusBadRequest, "invalid_multipart", "supply a single sourceFormat field")
			}
			val, readErr := readSmallField(part)
			_ = part.Close()
			if readErr != nil {
				return writeError(ctx, http.StatusBadRequest, "invalid_multipart", "invalid sourceFormat form field")
			}
			sourceFormat, seenSourceFormat = val, true
		case "file":
			if seenFile {
				_ = part.Close()
				return writeError(ctx, http.StatusBadRequest, "invalid_multipart", "supply a single file part")
			}
			seenFile = true
			fileName = part.FileName()
			if ct := part.Header.Get("Content-Type"); ct != "" {
				if partMedia, _, parseErr := mime.ParseMediaType(ct); parseErr == nil {
					switch partMedia {
					case "text/csv":
						partFormat = store.RecordImportFormatCSV
					case store.RecordImportContentTypeXLSX:
						partFormat = store.RecordImportFormatXLSX
					}
				}
			}
			f, createErr := os.CreateTemp("", "ones-record-import-*")
			if createErr != nil {
				_ = part.Close()
				return s.storeError(ctx, actor.RequestID, createErr)
			}
			tempFile = f
			written, copyErr := io.Copy(tempFile, io.LimitReader(part, store.MaxRecordImportBytes+1))
			_ = part.Close()
			if copyErr != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(copyErr, &tooLarge) {
					return writeError(ctx, http.StatusRequestEntityTooLarge, "import_file_too_large", "导入文件超过 10 MB 上限，请拆分后重试")
				}
				return writeError(ctx, http.StatusBadRequest, "invalid_import_file", "could not read uploaded file")
			}
			if written > store.MaxRecordImportBytes {
				return writeError(ctx, http.StatusRequestEntityTooLarge, "import_file_too_large", "导入文件超过 10 MB 上限，请拆分后重试")
			}
		default:
			_ = part.Close()
			return writeError(ctx, http.StatusBadRequest, "invalid_multipart", "unknown multipart field")
		}
	}

	if !validIdentifier(typeID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid work item typeId")
	}
	if !seenFile || tempFile == nil {
		return writeError(ctx, http.StatusBadRequest, "empty_import_file", "supply a file part to import")
	}
	if _, err := tempFile.Seek(0, io.SeekStart); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	effectiveFormat := format
	if effectiveFormat == "" {
		lowerName := strings.ToLower(strings.TrimSpace(fileName))
		if !strings.HasSuffix(lowerName, ".xlsx") && !strings.HasSuffix(lowerName, ".csv") {
			effectiveFormat = partFormat
		}
	}
	session, err := s.storage.CreateRecordImport(ctx, actor, projectID, store.CreateRecordImportInput{
		TypeID:       typeID,
		SourceFormat: sourceFormat,
		FileFormat:   effectiveFormat,
		FileName:     fileName,
		Content:      tempFile,
	})
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, session)
}

func (s service) recordImport(ctx kratoshttp.Context, actor store.Principal) error {
	projectID := ctx.Vars().Get("projectId")
	importID := ctx.Vars().Get("importId")
	session, err := s.storage.RecordImport(ctx, actor, projectID, importID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, session)
}

func (s service) updateRecordImportMapping(ctx kratoshttp.Context, actor store.Principal) error {
	projectID := ctx.Vars().Get("projectId")
	importID := ctx.Vars().Get("importId")
	input, ok := readJSONWithValidator[store.UpdateRecordImportMappingInput](ctx, maxJSONBody, validateUpdateRecordImportMappingJSON)
	if !ok {
		return nil
	}
	session, err := s.storage.UpdateRecordImportMapping(ctx, actor, projectID, importID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, session)
}

func validateUpdateRecordImportMappingJSON(raw []byte) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "expectedMappingRevision":
			return nil
		case "columns":
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil || items == nil {
				return errors.New("columns must be an array")
			}
			for _, item := range items {
				if err := validateObjectProperties(item, "index", "target", "ignored"); err != nil {
					return err
				}
			}
			return nil
		default:
			return errors.New("unknown import mapping property")
		}
	})
}

func (s service) previewRecordImport(ctx kratoshttp.Context, actor store.Principal) error {
	if requestHasBody(ctx.Request()) {
		return writeError(ctx, http.StatusBadRequest, "unexpected_body", "preview does not accept a request body")
	}
	projectID := ctx.Vars().Get("projectId")
	importID := ctx.Vars().Get("importId")
	result, err := s.storage.PreviewRecordImport(ctx, actor, projectID, importID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) applyRecordImport(ctx kratoshttp.Context, actor store.Principal) error {
	projectID := ctx.Vars().Get("projectId")
	importID := ctx.Vars().Get("importId")
	input, ok := readJSONWithValidator[store.ApplyRecordImportInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "previewHash")
	})
	if !ok {
		return nil
	}
	key, ok := readIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	input.IdempotencyKey = key
	session, err := s.storage.ApplyRecordImport(ctx, actor, projectID, importID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusAccepted, session)
}

func (s service) cancelRecordImport(ctx kratoshttp.Context, actor store.Principal) error {
	if requestHasBody(ctx.Request()) {
		return writeError(ctx, http.StatusBadRequest, "unexpected_body", "cancel does not accept a request body")
	}
	projectID := ctx.Vars().Get("projectId")
	importID := ctx.Vars().Get("importId")
	session, err := s.storage.CancelRecordImport(ctx, actor, projectID, importID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, session)
}

func (s service) recordImportErrors(ctx kratoshttp.Context, actor store.Principal) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	importID := ctx.Vars().Get("importId")
	params, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, values := range params {
		switch key {
		case "format":
			if len(values) > 1 {
				return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply a single value for format")
			}
		default:
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown import errors query parameter")
		}
	}
	format := params.Get("format")
	if format != "" && format != store.RecordImportFormatCSV && format != store.RecordImportFormatXLSX {
		return writeError(ctx, http.StatusBadRequest, "invalid_import_format", "format must be xlsx or csv")
	}
	result, err := s.storage.RecordImportErrors(ctx, actor, projectID, importID, format)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return writeExportAttachment(ctx, result.Content, result.ContentType, result.Filename, "", 0)
}
