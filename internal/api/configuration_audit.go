package api

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

var configurationAuditTimestampPattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func (s service) spaceConfigurationAudit(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readConfigurationAuditQuery(ctx, "space")
	if !ok {
		return nil
	}
	page, err := s.storage.SpaceConfigurationAudit(ctx, actor, ctx.Vars().Get("spaceId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.SpaceConfigurationAuditEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) spaceConfigurationAuditEvent(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "configuration audit event detail takes no query parameters")
	}
	vars := ctx.Vars()
	event, err := s.storage.SpaceConfigurationAuditEvent(ctx, actor, vars.Get("spaceId"), vars.Get("eventId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, event)
}

func (s service) projectConfigurationAudit(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readConfigurationAuditQuery(ctx, "project")
	if !ok {
		return nil
	}
	page, err := s.storage.ProjectConfigurationAudit(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.ProjectConfigurationAuditEntry{}
	}
	return ctx.JSON(http.StatusOK, page)
}

func (s service) projectConfigurationAuditEvent(ctx kratoshttp.Context, actor store.Principal) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "configuration audit event detail takes no query parameters")
	}
	vars := ctx.Vars()
	event, err := s.storage.ProjectConfigurationAuditEvent(ctx, actor, vars.Get("projectId"), vars.Get("eventId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, event)
}

func readConfigurationAuditQuery(ctx kratoshttp.Context, scope string) (store.SpaceConfigurationAuditQuery, bool) {
	var input store.SpaceConfigurationAuditQuery
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid configuration audit parameters")
		return input, false
	}
	for name, entries := range values {
		if len(entries) == 1 {
			switch name {
			case "limit", "cursor", "eventType", "actorMemberId", "from", "to":
				continue
			}
		}
		_ = writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown or repeated configuration audit query parameter")
		return input, false
	}
	paging, ok := readRecordPageValues(ctx, values, 512)
	if !ok {
		return input, false
	}
	if values.Has("cursor") && paging.Cursor == "" {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_cursor", "supply a cursor from a previous configuration audit page")
		return input, false
	}
	input = store.SpaceConfigurationAuditQuery{Limit: paging.Limit, Cursor: paging.Cursor,
		EventType: values.Get("eventType"), ActorMemberID: values.Get("actorMemberId")}
	if (values.Has("eventType") && !validIdentifier(input.EventType)) || (values.Has("actorMemberId") && !validIdentifier(input.ActorMemberID)) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_"+scope+"_configuration_audit_filter", "supply valid eventType and actorMemberId filters")
		return input, false
	}
	var fromErr, toErr error
	input.From, fromErr = configurationAuditTime(values, "from")
	input.To, toErr = configurationAuditTime(values, "to")
	if fromErr != nil || toErr != nil || (input.From != nil && input.To != nil && !input.From.Before(*input.To)) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_"+scope+"_configuration_audit_time_range", "supply RFC 3339 times with from earlier than to")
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
