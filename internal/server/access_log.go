package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-kratos/kratos/v3/transport"
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

type requestAccessLogKey struct{}

type requestAccessLog struct {
	requestID  string
	route      string
	errorCode  string
	panicked   bool
	errorAttrs []slog.Attr
	actor      []slog.Attr
	resources  []slog.Attr
}

// AccessLogFilter records one result for each HTTP request, including routers'
// unmatched responses. Register captures the static route on matched requests.
func AccessLogFilter(logger *slog.Logger) kratoshttp.FilterFunc {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			start := time.Now()
			state := &requestAccessLog{route: "unmatched"}
			state.requestID, _ = newRequestID()
			response.Header().Set("X-Request-ID", state.requestID)
			writer := &accessLogResponseWriter{ResponseWriter: response}
			ctx := context.WithValue(request.Context(), requestAccessLogKey{}, state)
			ctx, span := telemetry.StartHTTPServerSpan(ctx, request, state.requestID)
			if traceID := telemetry.TraceIDFromContext(ctx); traceID != "" {
				response.Header().Set("X-Trace-ID", traceID)
			}
			defer func() {
				abort := state.handlePanic(ctx, writer, recover())
				status := writer.status
				if status == 0 && !abort {
					status = http.StatusOK
				}
				elapsed := time.Since(start)
				telemetry.FinishHTTPServerSpan(span, state.route, request.Method, status, state.errorCode)
				telemetry.RecordHTTPRequest(ctx, state.route, request.Method, status, state.errorCode, elapsed)
				state.log(ctx, logger, request.Method, status, elapsed)
				if abort {
					// net/http closes partial responses without logging the original panic value.
					panic(http.ErrAbortHandler)
				}
			}()
			next.ServeHTTP(writer, request.WithContext(ctx))
		})
	}
}

func (state *requestAccessLog) handlePanic(ctx context.Context, writer *accessLogResponseWriter, value any) bool {
	if value == nil {
		return false
	}
	if value == http.ErrAbortHandler {
		state.errorCode = "request_aborted"
		return true
	}
	state.errorCode, state.panicked = "internal", true
	state.errorAttrs = telemetry.PanicLogAttrs(value)
	if writer.status != 0 {
		return true
	}
	headers := writer.Header()
	clear(headers)
	headers.Set("X-Request-ID", state.requestID)
	if traceID := telemetry.TraceIDFromContext(ctx); traceID != "" {
		headers.Set("X-Trace-ID", traceID)
	}
	headers.Set("Content-Type", "application/json")
	headers.Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusInternalServerError)
	_ = json.NewEncoder(writer).Encode(errorResponse{Code: state.errorCode, Message: "an internal error occurred", RequestID: state.requestID})
	return false
}

func (state *requestAccessLog) log(ctx context.Context, logger *slog.Logger, method string, status int, elapsed time.Duration) {
	level := slog.LevelInfo
	if status >= http.StatusInternalServerError || state.panicked {
		level = slog.LevelError
	}
	attrs := []slog.Attr{
		slog.String("event", "http.request.completed"), slog.String("method", accessLogMethod(method)),
		slog.String("route", state.route), slog.Int("status", status),
		slog.Float64("duration_ms", float64(elapsed)/float64(time.Millisecond)),
	}
	if state.requestID != "" {
		attrs = append(attrs, slog.String("request_id", state.requestID))
	}
	if traceAttrs := telemetry.TraceLogAttrs(ctx); len(traceAttrs) != 0 {
		attrs = append(attrs, traceAttrs...)
	}
	if state.errorCode != "" {
		attrs = append(attrs, slog.String("error_code", state.errorCode))
	}
	if state.panicked {
		attrs = append(attrs, slog.String("error_type", "panic"))
	}
	attrs = append(attrs, state.errorAttrs...)
	attrs = append(attrs, state.actor...)
	attrs = append(attrs, state.resources...)
	logger.LogAttrs(ctx, level, "HTTP request completed", attrs...)
}

func accessLogMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	default:
		return "OTHER"
	}
}

func captureAccessLogRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if state := currentRequestAccessLog(request.Context()); state != nil {
			// This filter runs on registered routes after Gorilla mux has matched one.
			// Kratos sets the static template on that request's transport.
			if server, ok := transport.FromServerContext(request.Context()); ok {
				if httpServer, ok := server.(kratoshttp.Transporter); ok {
					state.route = httpServer.PathTemplate()
				}
			}
		}
		next.ServeHTTP(response, request)
	})
}

func currentRequestAccessLog(ctx context.Context) *requestAccessLog {
	state, _ := ctx.Value(requestAccessLogKey{}).(*requestAccessLog)
	return state
}

func captureAccessLogMember(ctx context.Context, tenantID, memberID string) {
	state := currentRequestAccessLog(ctx)
	if state == nil {
		return
	}
	state.actor = []slog.Attr{slog.String("actor_kind", "member")}
	state.actor = appendAccessLogIdentifier(state.actor, "member_id", memberID)
	state.actor = appendAccessLogIdentifier(state.actor, "tenant_id", tenantID)
}

func captureAccessLogRuntime(ctx context.Context, tenantID, runtimeID string) {
	if state := currentRequestAccessLog(ctx); state != nil {
		state.actor = []slog.Attr{slog.String("actor_kind", "runtime")}
		state.actor = appendAccessLogIdentifier(state.actor, "runtime_id", runtimeID)
		state.actor = appendAccessLogIdentifier(state.actor, "tenant_id", tenantID)
	}
}

func captureAccessLogInstallation(ctx context.Context, tenantID, appID, installationID string) {
	state := currentRequestAccessLog(ctx)
	if state == nil {
		return
	}
	state.actor = []slog.Attr{slog.String("actor_kind", "application")}
	state.actor = appendAccessLogIdentifier(state.actor, "application_id", appID)
	state.actor = appendAccessLogIdentifier(state.actor, "installation_id", installationID)
	state.actor = appendAccessLogIdentifier(state.actor, "tenant_id", tenantID)
}

func captureAccessLogResources(ctx kratoshttp.Context) {
	state := currentRequestAccessLog(ctx)
	if state == nil {
		return
	}
	paths := ctx.Vars()
	for _, key := range []struct{ path, attribute string }{
		{"projectId", "project_id"}, {"spaceId", "space_id"}, {"recordId", "record_id"},
		{"viewId", "view_id"}, {"nodeId", "node_id"},
	} {
		state.resources = appendAccessLogIdentifier(state.resources, key.attribute, paths.Get(key.path))
	}
	if id := paths.Get("commentId"); workitemmodel.ValidRecordCommentID(id) {
		state.resources = append(state.resources, slog.String("comment_id", id))
	}
	var other []slog.Attr
	for _, key := range []string{
		"attachmentId", "boardId", "businessLineId", "chartId", "deliveryId", "entryId", "eventId", "fieldId", "groupId",
		"installationId", "linkId", "memberId", "notificationId", "presetId", "relationId", "requestId", "ruleId",
		"snapshotId", "sourceId", "subscriptionId", "targetId", "taskId", "teamId", "templateId", "typeId",
	} {
		other = appendAccessLogIdentifier(other, key, paths.Get(key))
	}
	if len(other) != 0 {
		state.resources = append(state.resources, slog.Attr{Key: "resource_ids", Value: slog.GroupValue(other...)})
	}
}

func appendAccessLogIdentifier(attrs []slog.Attr, key, value string) []slog.Attr {
	if validIdentifier(value) {
		return append(attrs, slog.String(key, value))
	}
	return attrs
}

func captureAccessLogErrorCode(ctx context.Context, code string) {
	if state := currentRequestAccessLog(ctx); state != nil && validIdentifier(code) {
		state.errorCode = code
	}
}

func logRequestFailure(ctx context.Context, message, requestID string, err error) {
	attrs := telemetry.ErrorLogAttrs(err)
	if state := currentRequestAccessLog(ctx); state != nil {
		state.errorAttrs = attrs
		return
	}
	attrs = append(attrs, slog.String("request_id", requestID))
	attrs = append(attrs, telemetry.TraceLogAttrs(ctx)...)
	slog.LogAttrs(ctx, slog.LevelError, message, attrs...)
}

type accessLogResponseWriter struct {
	http.ResponseWriter
	status int
}

func (writer *accessLogResponseWriter) WriteHeader(status int) {
	if writer.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		writer.status = status
	}
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *accessLogResponseWriter) Write(data []byte) (int, error) {
	if writer.status == 0 {
		writer.status = http.StatusOK
	}
	return writer.ResponseWriter.Write(data)
}

func (writer *accessLogResponseWriter) Unwrap() http.ResponseWriter {
	return writer.ResponseWriter
}

func (writer *accessLogResponseWriter) FlushError() error {
	err := http.NewResponseController(writer.ResponseWriter).Flush()
	if !errors.Is(err, http.ErrNotSupported) && writer.status == 0 {
		writer.status = http.StatusOK
	}
	return err
}
