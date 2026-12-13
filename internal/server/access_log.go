package server

import (
	"context"
	"log/slog"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/server/httpbase"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry/pglog"
)

// AccessLogFilter records one result for each HTTP request, including unmatched responses.
func AccessLogFilter(logger *slog.Logger) kratoshttp.FilterFunc {
	return httpbase.Filter(logger, nil, pglog.Details)
}

func captureAccessLogMember(ctx context.Context, tenantID, memberID string) {
	state := httpbase.Current(ctx)
	if state == nil {
		return
	}
	state.Actor = []slog.Attr{slog.String("actor_kind", "member")}
	state.Actor = appendAccessLogIdentifier(state.Actor, "member_id", memberID)
	state.Actor = appendAccessLogIdentifier(state.Actor, "tenant_id", tenantID)
}

func captureAccessLogRuntime(ctx context.Context, tenantID, runtimeID string) {
	if state := httpbase.Current(ctx); state != nil {
		state.Actor = []slog.Attr{slog.String("actor_kind", "runtime")}
		state.Actor = appendAccessLogIdentifier(state.Actor, "runtime_id", runtimeID)
		state.Actor = appendAccessLogIdentifier(state.Actor, "tenant_id", tenantID)
	}
}

func captureAccessLogInstallation(ctx context.Context, tenantID, appID, installationID string) {
	state := httpbase.Current(ctx)
	if state == nil {
		return
	}
	state.Actor = []slog.Attr{slog.String("actor_kind", "application")}
	state.Actor = appendAccessLogIdentifier(state.Actor, "application_id", appID)
	state.Actor = appendAccessLogIdentifier(state.Actor, "installation_id", installationID)
	state.Actor = appendAccessLogIdentifier(state.Actor, "tenant_id", tenantID)
}

func captureAccessLogResources(ctx kratoshttp.Context) {
	state := httpbase.Current(ctx)
	if state == nil {
		return
	}
	paths := ctx.Vars()
	for _, key := range []struct{ path, attribute string }{
		{"projectId", "project_id"}, {"spaceId", "space_id"}, {"recordId", "record_id"},
		{"viewId", "view_id"}, {"nodeId", "node_id"},
	} {
		state.Resources = appendAccessLogIdentifier(state.Resources, key.attribute, paths.Get(key.path))
	}
	if id := paths.Get("commentId"); workitemmodel.ValidRecordCommentID(id) {
		state.Resources = append(state.Resources, slog.String("comment_id", id))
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
		state.Resources = append(state.Resources, slog.Attr{Key: "resource_ids", Value: slog.GroupValue(other...)})
	}
}

func appendAccessLogIdentifier(attrs []slog.Attr, key, value string) []slog.Attr {
	if validIdentifier(value) {
		return append(attrs, slog.String(key, value))
	}
	return attrs
}

func captureAccessLogErrorCode(ctx context.Context, code string) {
	if state := httpbase.Current(ctx); state != nil && validIdentifier(code) {
		state.ErrorCode = code
	}
}

func logRequestFailure(ctx context.Context, message, requestID string, err error) {
	attrs := telemetry.ErrorLogAttrs(err, pglog.Details)
	if state := httpbase.Current(ctx); state != nil {
		state.ErrorAttrs = attrs
		return
	}
	attrs = append(attrs, slog.String("request_id", requestID))
	attrs = append(attrs, telemetry.TraceLogAttrs(ctx)...)
	slog.LogAttrs(ctx, slog.LevelError, message, attrs...)
}
