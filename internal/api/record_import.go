package api

import (
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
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
