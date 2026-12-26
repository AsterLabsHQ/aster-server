package importexport

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

const (
	maxImportMultipartOverhead = 1 << 20
	maxImportFormFieldBytes    = 1024
)

func (h *Handler) recordImportTemplate(ctx kratoshttp.Context, actor importexportbiz.Actor) error {
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	params, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, values := range params {
		switch key {
		case "typeId", "format":
			if len(values) > 1 {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply a single value for "+key)
			}
		default:
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown import template query parameter")
		}
	}
	typeID := params.Get("typeId")
	if !h.hooks.ValidIdentifier(typeID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid work item typeId")
	}
	format := params.Get("format")
	if format != "" && format != importexportbiz.RecordImportFormatCSV && format != importexportbiz.RecordImportFormatXLSX {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_import_format", "format must be xlsx or csv")
	}
	result, err := h.service.RecordImportTemplate(ctx, actor, projectID, typeID, format)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return h.hooks.WriteAttachment(ctx, result.Content, result.ContentType, result.Filename)
}

func (h *Handler) createRecordImport(ctx kratoshttp.Context, actor importexportbiz.Actor) error {
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	request := ctx.Request()
	mediaType, params, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return h.hooks.WriteError(ctx, http.StatusUnsupportedMediaType, "unsupported_media_type", "send a multipart/form-data body")
	}
	const bodyLimit = importexportbiz.MaxRecordImportBytes + maxImportMultipartOverhead
	if request.ContentLength > bodyLimit {
		return h.hooks.WriteError(ctx, http.StatusRequestEntityTooLarge, "import_file_too_large", "导入文件超过 10 MB 上限，请拆分后重试")
	}
	_ = http.NewResponseController(ctx.Response()).SetReadDeadline(time.Now().Add(60 * time.Second))
	limited := h.hooks.LimitRequestBody(ctx, bodyLimit)
	defer limited.Close()

	reader := multipart.NewReader(limited, params["boundary"])
	var typeID, mode, format, partFormat, sourceFormat, fileName string
	var seenTypeID, seenMode, seenFormat, seenSourceFormat, seenFile bool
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
				return h.hooks.WriteError(ctx, http.StatusRequestEntityTooLarge, "import_file_too_large", "导入文件超过 10 MB 上限，请拆分后重试")
			}
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_multipart", "could not read multipart form data")
		}
		name := part.FormName()
		switch name {
		case "typeId":
			if seenTypeID {
				_ = part.Close()
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_multipart", "supply a single typeId field")
			}
			val, readErr := readSmallField(part)
			_ = part.Close()
			if readErr != nil {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_multipart", "invalid typeId form field")
			}
			typeID, seenTypeID = val, true
		case "mode":
			if seenMode {
				_ = part.Close()
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_multipart", "supply a single mode field")
			}
			val, readErr := readSmallField(part)
			_ = part.Close()
			if readErr != nil {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_multipart", "invalid mode form field")
			}
			mode, seenMode = val, true
		case "format":
			if seenFormat {
				_ = part.Close()
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_multipart", "supply a single format field")
			}
			val, readErr := readSmallField(part)
			_ = part.Close()
			if readErr != nil {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_multipart", "invalid format form field")
			}
			format, seenFormat = val, true
		case "sourceFormat":
			if seenSourceFormat {
				_ = part.Close()
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_multipart", "supply a single sourceFormat field")
			}
			val, readErr := readSmallField(part)
			_ = part.Close()
			if readErr != nil {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_multipart", "invalid sourceFormat form field")
			}
			sourceFormat, seenSourceFormat = val, true
		case "file":
			if seenFile {
				_ = part.Close()
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_multipart", "supply a single file part")
			}
			seenFile = true
			fileName = part.FileName()
			if ct := part.Header.Get("Content-Type"); ct != "" {
				if partMedia, _, parseErr := mime.ParseMediaType(ct); parseErr == nil {
					switch partMedia {
					case "text/csv":
						partFormat = importexportbiz.RecordImportFormatCSV
					case importexportbiz.RecordImportContentTypeXLSX:
						partFormat = importexportbiz.RecordImportFormatXLSX
					}
				}
			}
			f, createErr := os.CreateTemp("", "ones-record-import-*")
			if createErr != nil {
				_ = part.Close()
				return h.hooks.HandleError(ctx, actor.RequestID, createErr)
			}
			tempFile = f
			written, copyErr := io.Copy(tempFile, io.LimitReader(part, importexportbiz.MaxRecordImportBytes+1))
			_ = part.Close()
			if copyErr != nil {
				var tooLarge *http.MaxBytesError
				if errors.As(copyErr, &tooLarge) {
					return h.hooks.WriteError(ctx, http.StatusRequestEntityTooLarge, "import_file_too_large", "导入文件超过 10 MB 上限，请拆分后重试")
				}
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_import_file", "could not read uploaded file")
			}
			if written > importexportbiz.MaxRecordImportBytes {
				return h.hooks.WriteError(ctx, http.StatusRequestEntityTooLarge, "import_file_too_large", "导入文件超过 10 MB 上限，请拆分后重试")
			}
		default:
			_ = part.Close()
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_multipart", "unknown multipart field")
		}
	}

	if !h.hooks.ValidIdentifier(typeID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid work item typeId")
	}
	if !seenFile || tempFile == nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "empty_import_file", "supply a file part to import")
	}
	if _, err := tempFile.Seek(0, io.SeekStart); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	effectiveFormat := format
	if effectiveFormat == "" {
		lowerName := strings.ToLower(strings.TrimSpace(fileName))
		if !strings.HasSuffix(lowerName, ".xlsx") && !strings.HasSuffix(lowerName, ".csv") {
			effectiveFormat = partFormat
		}
	}
	session, err := h.service.CreateRecordImport(ctx, actor, projectID, importexportbiz.CreateRecordImportInput{
		TypeID:       typeID,
		Mode:         mode,
		SourceFormat: sourceFormat,
		FileFormat:   effectiveFormat,
		FileName:     fileName,
		Content:      tempFile,
	})
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, session)
}

func (h *Handler) recordImport(ctx kratoshttp.Context, actor importexportbiz.Actor) error {
	projectID := ctx.Vars().Get("projectId")
	importID := ctx.Vars().Get("importId")
	session, err := h.service.RecordImport(ctx, actor, projectID, importID)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, session)
}

func (h *Handler) updateRecordImportMapping(ctx kratoshttp.Context, actor importexportbiz.Actor) error {
	projectID := ctx.Vars().Get("projectId")
	importID := ctx.Vars().Get("importId")
	input, ok := readJSON[importexportbiz.UpdateRecordImportMappingInput](h, ctx, h.validateUpdateRecordImportMappingJSON)
	if !ok {
		return nil
	}
	session, err := h.service.UpdateRecordImportMapping(ctx, actor, projectID, importID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, session)
}

func (h *Handler) validateUpdateRecordImportMappingJSON(raw []byte) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "expectedMappingRevision":
			return nil
		case "columns":
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil || items == nil {
				return errors.New("columns must be an array")
			}
			for _, item := range items {
				if err := h.hooks.ValidateObjectProperties(item, "index", "target", "ignored"); err != nil {
					return err
				}
			}
			return nil
		default:
			return errors.New("unknown import mapping property")
		}
	})
}

func (h *Handler) previewRecordImport(ctx kratoshttp.Context, actor importexportbiz.Actor) error {
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_body", "preview does not accept a request body")
	}
	projectID := ctx.Vars().Get("projectId")
	importID := ctx.Vars().Get("importId")
	result, err := h.service.PreviewRecordImport(ctx, actor, projectID, importID)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) applyRecordImport(ctx kratoshttp.Context, actor importexportbiz.Actor) error {
	projectID := ctx.Vars().Get("projectId")
	importID := ctx.Vars().Get("importId")
	input, ok := readJSON[importexportbiz.ApplyRecordImportInput](h, ctx, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "previewHash")
	})
	if !ok {
		return nil
	}
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	input.IdempotencyKey = key
	session, err := h.service.ApplyRecordImport(ctx, actor, projectID, importID, input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusAccepted, session)
}

func (h *Handler) cancelRecordImport(ctx kratoshttp.Context, actor importexportbiz.Actor) error {
	if h.hooks.RequestHasBody(ctx.Request()) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "unexpected_body", "cancel does not accept a request body")
	}
	projectID := ctx.Vars().Get("projectId")
	importID := ctx.Vars().Get("importId")
	session, err := h.service.CancelRecordImport(ctx, actor, projectID, importID)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, session)
}

func (h *Handler) recordImportErrors(ctx kratoshttp.Context, actor importexportbiz.Actor) error {
	projectID := ctx.Vars().Get("projectId")
	if !h.hooks.ValidIdentifier(projectID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	importID := ctx.Vars().Get("importId")
	params, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, values := range params {
		switch key {
		case "format":
			if len(values) > 1 {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply a single value for format")
			}
		default:
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown import errors query parameter")
		}
	}
	format := params.Get("format")
	if format != "" && format != importexportbiz.RecordImportFormatCSV && format != importexportbiz.RecordImportFormatXLSX {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_import_format", "format must be xlsx or csv")
	}
	result, err := h.service.RecordImportErrors(ctx, actor, projectID, importID, format)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return h.hooks.WriteAttachment(ctx, result.Content, result.ContentType, result.Filename)
}
