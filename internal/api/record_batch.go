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
