package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/server/httpbase"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

const maxJSONBody = 1 << 16

const maxRecordValueJSONBody = 1 << 18

// maxRecordRowsJSONBody fits 500 work items that each bring their own values.
const maxRecordRowsJSONBody = 1 << 21

const maxConfigJSONBody = 1 << 20

var identifierPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,128}$`)

func validIdentifier(value string) bool {
	return identifierPattern.MatchString(value)
}

func validPathIdentifier(name, value string) bool {
	switch name {
	case "recordId", "taskId", "sourceId", "targetId":
		// The link deletion route uses sourceId and targetId for its two work items.
		return workitemmodel.ValidWorkItemID(value)
	case "channelId":
		return platformid.IsValidUUIDv7(value)
	case "chartId":
		return viewsmodel.ValidMetricChartID(value)
	case "boardId":
		return viewsmodel.ValidMetricBoardID(value)
	case "snapshotId":
		return viewsmodel.ValidMetricChartSnapshotID(value)
	case "importId", "exportId", "batchId", "uploadId", "attachmentId", "runId", "presetId":
		return platformid.IsValidUUIDv7(value)
	case "domain":
		return len(value) >= 1 && len(value) <= 253 && !strings.ContainsAny(value, "/\\ \t\r\n\x00")
	default:
		return validIdentifier(value)
	}
}

func requestHasBody(request *http.Request) bool {
	if request.ContentLength > 0 {
		return true
	}
	if request.Body == nil || request.Body == http.NoBody {
		return false
	}
	// Check streamed requests without consuming more than one byte.
	var firstByte [1]byte
	_, err := io.ReadFull(request.Body, firstByte[:])
	return err != io.EOF
}

func limitRequestBody(ctx kratoshttp.Context, limit int64) io.ReadCloser {
	response := ctx.Response()
	// MaxBytesReader tells the server to close an oversized request via a
	// private writer method that does not follow Unwrap.
	if wrapped, ok := response.(*httpbase.ResponseWriter); ok {
		response = wrapped.Unwrap()
	}
	return http.MaxBytesReader(response, ctx.Request().Body, limit)
}

func validIdentifiers(values []string) bool {
	for _, value := range values {
		if !validIdentifier(value) {
			return false
		}
	}
	return true
}

func readIdempotencyKey(ctx kratoshttp.Context) (string, bool) {
	keys := ctx.Header().Values("Idempotency-Key")
	if len(keys) == 0 {
		return "", true
	}
	if len(keys) != 1 || !validIdentifier(keys[0]) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_idempotency_key", "supply one idempotency key of up to 128 letters, digits, dots, underscores or hyphens")
		return "", false
	}
	return keys[0], true
}

func newRequestID() (string, error) {
	return platformid.NewRequestID()
}

func ensureRequestID(ctx kratoshttp.Context) (string, error) {
	state := httpbase.Current(ctx)
	if state != nil && state.RequestID != "" {
		return state.RequestID, nil
	}
	id, err := newRequestID()
	if err == nil {
		ctx.Response().Header().Set("X-Request-ID", id)
		if state != nil {
			state.RequestID = id
		}
	}
	return id, err
}

func writeOAuthError(ctx kratoshttp.Context, status int, code, description string) error {
	captureAccessLogErrorCode(ctx, code)
	if status == http.StatusUnauthorized {
		ctx.Response().Header().Set("WWW-Authenticate", `Basic realm="ones-applications"`)
	}
	return ctx.JSON(status, struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}{code, description})
}

func readJSONWithValidator[T any](ctx kratoshttp.Context, sizeLimit int64, validate func([]byte) error) (T, bool) {
	var input T
	if !readJSONInto(ctx, sizeLimit, validate, &input) {
		var zero T
		return zero, false
	}
	return input, true
}

func readJSONInto(ctx kratoshttp.Context, sizeLimit int64, validate func([]byte) error, target any) bool {
	request := ctx.Request()
	contentType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		_ = writeError(ctx, http.StatusUnsupportedMediaType, "unsupported_media_type", "send an application/json body")
		return false
	}
	reader := limitRequestBody(ctx, sizeLimit)
	defer reader.Close()
	decoder := json.NewDecoder(reader)
	var raw json.RawMessage
	if err := decoder.Decode(&raw); err != nil {
		writeJSONError(ctx, err)
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		writeJSONError(ctx, err)
		return false
	}
	if err := validate(raw); err != nil {
		writeJSONError(ctx, err)
		return false
	}
	if err := routeauth.DecodeJSON(ctx, raw, target); err != nil {
		writeJSONError(ctx, err)
		return false
	}
	return true
}

// validateObject rejects ambiguous duplicates and explicit nulls before the
// typed decoder treats optional fields as omitted.
func validateObject(raw []byte) error {
	return validateObjectMembers(raw, true, nil)
}

func validateObjectMembers(raw []byte, foldNames bool, visit func(string, json.RawMessage) error, nullableFields ...string) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return errors.New("expected an object")
	}
	names := make(map[string]struct{})
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		field, ok := token.(string)
		if !ok {
			return errors.New("expected an object field")
		}
		name := field
		if foldNames {
			name = strings.ToLower(field)
		}
		if _, seen := names[name]; seen {
			return errors.New("duplicate object field")
		}
		names[name] = struct{}{}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		if bytes.Equal(value, []byte("null")) && !slices.Contains(nullableFields, name) {
			return errors.New("explicit null field")
		}
		if visit != nil {
			if err := visit(name, value); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateObjectProperties(raw []byte, properties ...string) error {
	if err := validateObject(raw); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for key := range fields {
		if !slices.Contains(properties, key) {
			return errors.New("unknown object property")
		}
	}
	return nil
}

func writeJSONError(ctx kratoshttp.Context, err error) {
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		_ = writeError(ctx, http.StatusRequestEntityTooLarge, "body_too_large", "the request body exceeds this operation's limit")
		return
	}
	_ = writeError(ctx, http.StatusBadRequest, "invalid_json", "expected one JSON object matching the operation schema")
}

func nonnegativeJSONRevision(raw json.RawMessage) bool {
	var revision *int64
	return json.Unmarshal(raw, &revision) == nil && revision != nil && *revision >= 0
}

func canonicalPlanningUUID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func validatePlanningIdentifierList(raw json.RawMessage, minItems, maxItems int, validID func(string) bool) error {
	var ids []string
	if json.Unmarshal(raw, &ids) != nil || ids == nil || len(ids) < minItems || len(ids) > maxItems {
		return errors.New("expected an identifier array within the allowed size")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !validID(id) || seen[id] {
			return errors.New("identifier array entries must be valid and distinct")
		}
		seen[id] = true
	}
	return nil
}

func readRecycleBinPage(ctx kratoshttp.Context) (workitemmodel.RecordPageQuery, bool) {
	values, err := routeauth.Query(ctx)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
		return workitemmodel.RecordPageQuery{}, false
	}
	for key := range values {
		if key != "limit" && key != "cursor" {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown recycle bin query parameter")
			return workitemmodel.RecordPageQuery{}, false
		}
	}
	return readRecordPageValues(ctx, values, 512)
}

func readRecycleBinRestoreRevision(ctx kratoshttp.Context, resource string) (int64, bool) {
	input, ok := readJSONWithValidator[struct {
		Revision *int64 `json:"revision"`
	}](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "revision")
	})
	if !ok {
		return 0, false
	}
	if input.Revision == nil {
		writeJSONError(ctx, errors.New("revision is required"))
		return 0, false
	}
	if *input.Revision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply the current deleted "+resource+" revision")
		return 0, false
	}
	return *input.Revision, true
}

func readLifecycleDeleteRevision(ctx kratoshttp.Context, resource string) (int64, bool) {
	values, err := routeauth.Query(ctx)
	if err != nil || len(values) != 1 || len(values["revision"]) != 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply one current "+resource+" lifecycle revision")
		return 0, false
	}
	revision, err := strconv.ParseInt(values.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "invalid "+resource+" lifecycle revision")
		return 0, false
	}
	if requestHasBody(ctx.Request()) {
		_ = writeError(ctx, http.StatusBadRequest, "unexpected_request_body", "deleting a "+resource+" takes no request body")
		return 0, false
	}
	return revision, true
}

func readPermissionGroupJSON(ctx kratoshttp.Context, target any) bool {
	return readJSONInto(ctx, maxRecordValueJSONBody, validateConfigurationJSON, target)
}

func readRecordPage(ctx kratoshttp.Context) (workitemmodel.RecordPageQuery, bool) {
	values, queryErr := routeauth.Query(ctx)
	if queryErr != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
		return workitemmodel.RecordPageQuery{}, false
	}
	return readRecordPageValues(ctx, values, 512)
}

func readRecordPageValues(ctx kratoshttp.Context, values url.Values, cursorLimit int) (workitemmodel.RecordPageQuery, bool) {
	input := workitemmodel.RecordPageQuery{Limit: 50, Cursor: values.Get("cursor")}
	if len(values["limit"]) > 1 || len(values["cursor"]) > 1 || len(input.Cursor) > cursorLimit {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply a single limit and cursor")
		return input, false
	}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			_ = writeError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
			return input, false
		}
		input.Limit = limit
	}
	return input, true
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

func validNodeConclusionComment(comment string) bool {
	return !strings.ContainsRune(comment, 0) && utf8.RuneCountInString(comment) <= 1000
}
