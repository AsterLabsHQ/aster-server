package definition

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

var configurationAuditTimestampPattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func (h *Handler) SpaceAudit(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := h.readConfigurationAuditQuery(ctx, "invalid_space_audit_filter", "invalid_space_audit_time_range")
	if !ok {
		return nil
	}
	page, err := h.service.SpaceAudit(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []definitionbiz.SpaceAuditEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) SpaceAuditEvent(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "configuration audit event detail takes no query parameters")
	}
	vars := ctx.Vars()
	event, err := h.service.SpaceAuditEvent(ctx, actor, vars.Get("spaceId"), vars.Get("eventId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, event)
}

func (h *Handler) ProjectConfigurationAudit(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	input, ok := h.readConfigurationAuditQuery(ctx, "invalid_project_configuration_audit_filter", "invalid_project_configuration_audit_time_range")
	if !ok {
		return nil
	}
	page, err := h.service.ProjectConfigurationAudit(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []definitionbiz.ProjectConfigurationAuditEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (h *Handler) ProjectConfigurationAuditEvent(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "configuration audit event detail takes no query parameters")
	}
	vars := ctx.Vars()
	event, err := h.service.ProjectConfigurationAuditEvent(ctx, actor, vars.Get("projectId"), vars.Get("eventId"))
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, event)
}

func (h *Handler) readConfigurationAuditQuery(ctx kratoshttp.Context, filterCode, timeRangeCode string) (definitionbiz.SpaceAuditQuery, bool) {
	var input definitionbiz.SpaceAuditQuery
	values, err := routeauth.Query(ctx)
	if err != nil {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid configuration audit parameters")
		return input, false
	}
	for name, entries := range values {
		if len(entries) == 1 {
			switch name {
			case "limit", "cursor", "eventType", "actorMemberId", "from", "to":
				continue
			}
		}
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated configuration audit query parameter")
		return input, false
	}
	paging, ok := h.hooks.ReadRecordPageValues(ctx, values, 512)
	if !ok {
		return input, false
	}
	if values.Has("cursor") && paging.Cursor == "" {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous configuration audit page")
		return input, false
	}
	input = definitionbiz.SpaceAuditQuery{Limit: paging.Limit, Cursor: paging.Cursor,
		EventType: values.Get("eventType"), ActorMemberID: values.Get("actorMemberId")}
	if (values.Has("eventType") && !h.hooks.ValidIdentifier(input.EventType)) || (values.Has("actorMemberId") && !h.hooks.ValidIdentifier(input.ActorMemberID)) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, filterCode, "supply valid eventType and actorMemberId filters")
		return input, false
	}
	var fromErr, toErr error
	input.From, fromErr = configurationAuditTime(values, "from")
	input.To, toErr = configurationAuditTime(values, "to")
	if fromErr != nil || toErr != nil || (input.From != nil && input.To != nil && !input.From.Before(*input.To)) {
		_ = h.hooks.WriteError(ctx, http.StatusBadRequest, timeRangeCode, "supply RFC 3339 times with from earlier than to")
		return input, false
	}
	return input, true
}

func configurationAuditTime(values url.Values, name string) (*time.Time, error) {
	if !values.Has(name) {
		return nil, nil
	}
	value := values.Get(name)
	if !configurationAuditTimestampPattern.MatchString(value) {
		return nil, errors.New("expected an RFC 3339 timestamp")
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, err
	}
	utc := parsed.UTC()
	return &utc, nil
}
