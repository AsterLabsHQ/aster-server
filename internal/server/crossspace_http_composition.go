package server

import (
	"net/http"
	"net/url"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	crossspaceapi "github.com/AsterLabsHQ/aster-server/internal/service/crossspace"
)

func crossSpaceJSONValidation() crossspaceapi.JSONValidation {
	return crossspaceapi.JSONValidation{
		ObjectProperties: validateObjectProperties,
		ObjectMembers:    validateObjectMembers,
	}
}

func newCrossSpaceHTTPHandler(service crossspaceapi.Service) *crossspaceapi.Handler {
	return crossspaceapi.NewHandler(service, crossspaceapi.Hooks{
		Validation: crossSpaceJSONValidation(),
		ReadJSON:   readJSONInto,
		ReadPage: func(ctx kratoshttp.Context, values url.Values, cursorLimit int) (crossspacemodel.ReceiptPageQuery, bool) {
			input, ok := readRecordPageValues(ctx, values, cursorLimit)
			return crossspacemodel.ReceiptPageQuery(input), ok
		},
		ReadAdjustable:       readAdjustableLinkCandidateQuery,
		ValidViewSource:      validViewSourceQuery,
		WriteError:           writeErrorWithDetails,
		LogFailure:           logRequestFailure,
		JSONBodyLimit:        maxJSONBody,
		ConfigBodyLimit:      maxConfigJSONBody,
		RecordValueBodyLimit: maxRecordValueJSONBody,
	})
}

func validViewSourceQuery(values url.Values) bool {
	if !values.Has("viewId") && !values.Has("sourceId") {
		return true
	}
	return validIdentifier(values.Get("viewId")) && validIdentifier(values.Get("sourceId"))
}

func readAdjustableLinkCandidateQuery(ctx kratoshttp.Context, values url.Values) (bool, bool) {
	if !values.Has("adjustable") || values.Get("adjustable") == "false" {
		return false, true
	}
	if values.Get("adjustable") != "true" || !values.Has("viewId") {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "adjustable must be a boolean and requires a configured view")
		return false, false
	}
	if strings.TrimSpace(values.Get("search")) == "" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_search", "supply a search term to find adjustable candidates")
		return false, false
	}
	return true, true
}
