package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) previewRecordBatchUpdate(ctx kratoshttp.Context, actor store.Principal) error {
	return s.recordBatchUpdate(ctx, actor, false)
}

func (s service) applyRecordBatchUpdate(ctx kratoshttp.Context, actor store.Principal) error {
	return s.recordBatchUpdate(ctx, actor, true)
}

func (s service) recordBatchUpdate(ctx kratoshttp.Context, actor store.Principal, apply bool) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSONWithValidator[store.RecordBatchUpdateInput](ctx, maxRecordValueJSONBody, func(raw []byte) error {
		return validateRecordBatchUpdateJSON(raw, apply)
	})
	if !ok {
		return nil
	}
	if apply {
		key, ok := readIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		input.IdempotencyKey = key
		result, err := s.storage.ApplyRecordBatchUpdate(ctx, actor, projectID, input)
		if err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		return ctx.JSON(http.StatusOK, result)
	}
	result, err := s.storage.PreviewRecordBatchUpdate(ctx, actor, projectID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateRecordBatchUpdateJSON(raw []byte, apply bool) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "expectedConfigRevision", "assigneeIds":
			return nil
		case "previewHash":
			if apply {
				return nil
			}
		case "values":
			return validateFieldAssignmentsJSON(value)
		case "schedule":
			return validateObjectProperties(value, "startDate", "dueDate", "estimateMinutes")
		case "items":
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil {
				return err
			}
			for _, item := range items {
				if err := validateObjectProperties(item, "id", "revision"); err != nil {
					return err
				}
			}
			return nil
		}
		return errors.New("unknown batch update property")
	})
}

func (s service) exportRecords(ctx kratoshttp.Context, actor store.Principal) error {
	projectID := ctx.Vars().Get("projectId")
	if !validIdentifier(projectID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project identifier")
	}
	input, ok := readJSONWithValidator[store.RecordExportInput](ctx, maxRecordValueJSONBody, validateRecordExportJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.ExportRecords(ctx, actor, projectID, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	filename := result.Filename
	if filename == "" {
		if input.Format == store.RecordImportFormatXLSX {
			filename = "work-items.xlsx"
		} else {
			filename = "work-items.csv"
		}
	}
	contentType := result.ContentType
	if contentType == "" {
		if input.Format == store.RecordImportFormatXLSX {
			contentType = store.RecordImportContentTypeXLSX
		} else {
			contentType = store.RecordImportContentTypeCSV
		}
	}
	payload := result.Content
	if payload == nil {
		payload = result.CSV
	}
	return writeExportAttachment(ctx, payload, contentType, filename, "X-Exported-Records", result.Count)
}

func writeCSVAttachment(ctx kratoshttp.Context, result store.RecordExportResult, filename, countHeader string) error {
	payload := result.CSV
	if payload == nil {
		payload = result.Content
	}
	return writeExportAttachment(ctx, payload, store.RecordImportContentTypeCSV, filename, countHeader, result.Count)
}

func writeExportAttachment(ctx kratoshttp.Context, content []byte, contentType, filename, countHeader string, count int) error {
	headers := ctx.Response().Header()
	headers.Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	headers.Set("Cache-Control", "no-store")
	headers.Set("X-Content-Type-Options", "nosniff")
	if countHeader != "" {
		headers.Set(countHeader, strconv.Itoa(count))
	}
	return ctx.Blob(http.StatusOK, contentType, content)
}

func validateRecordExportJSON(raw []byte) error {
	var selection, query, omitUnavailable bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "columns":
			return nil
		case "format":
			var format string
			if json.Unmarshal(value, &format) != nil || (format != store.RecordImportFormatCSV && format != store.RecordImportFormatXLSX) {
				return errors.New("format must be csv or xlsx")
			}
			return nil
		case "importable":
			var enabled bool
			if json.Unmarshal(value, &enabled) != nil {
				return errors.New("importable must be a boolean")
			}
			return nil
		case "omitUnavailable":
			omitUnavailable = true
			return nil
		case "recordIds":
			selection = true
			var ids []string
			if json.Unmarshal(value, &ids) != nil || len(ids) == 0 {
				return errors.New("explicit export selection must contain records")
			}
			return nil
		case "query":
			query = true
			if err := validateObjectProperties(value, "typeIds", "statusIds", "search", "assigneeId", "businessLineId", "businessLineFilter", "viewId", "filter", "sort", "formulaSort"); err != nil {
				return err
			}
			return validateRecordQueryJSON(value)
		default:
			return errors.New("unknown record export property")
		}
	})
	if err == nil && selection && query {
		return errors.New("choose either a query or specific records")
	}
	if err == nil && omitUnavailable && !selection {
		return errors.New("omitUnavailable requires recordIds")
	}
	return err
}
