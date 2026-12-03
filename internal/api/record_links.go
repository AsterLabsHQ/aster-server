package api

import (
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) listRecordLinks(ctx kratoshttp.Context, actor store.Principal) error {
	values, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, entries := range values {
		switch key {
		case "direction", "relationId", "viewId", "sourceId":
			if len(entries) != 1 || entries[0] == "" {
				return writeError(ctx, http.StatusBadRequest, "invalid_record_link_query", "supply one nonempty value for "+key)
			}
		case "cursor", "limit":
		default:
			return writeError(ctx, http.StatusBadRequest, "invalid_query", "unknown record link query parameter")
		}
	}
	if !validViewSourceQuery(values) || (values.Has("viewId") && (values.Has("direction") || values.Has("relationId"))) {
		return writeError(ctx, http.StatusBadRequest, "invalid_record_link_query", "supply viewId and sourceId together, or a direct relation and direction")
	}
	pagination, ok := readRecordPageValues(ctx, values, 2048)
	if !ok {
		return nil
	}
	input := store.RecordLinkQueryInput{Direction: values.Get("direction"), RelationID: values.Get("relationId"),
		ViewID: values.Get("viewId"), SourceID: values.Get("sourceId"), Limit: pagination.Limit, Cursor: pagination.Cursor}
	vars := ctx.Vars()
	page, err := s.storage.ListRecordLinks(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, page)
}

func validViewSourceQuery(values url.Values) bool {
	if !values.Has("viewId") && !values.Has("sourceId") {
		return true
	}
	return validIdentifier(values.Get("viewId")) && validIdentifier(values.Get("sourceId"))
}

func (s service) createRecordLinkFromView(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CreateRecordLinkFromViewInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "viewId", "sourceId", "recordId", "expectedConfigRevision",
			"expectedFormId", "expectedAnchorRevision")
	})
	if !ok {
		return nil
	}
	if !validIdentifier(input.ViewID) || !validIdentifier(input.SourceID) || !validIdentifier(input.ExpectedFormID) || !input.ExpectedAnchorRevision.Valid() {
		return writeError(ctx, http.StatusBadRequest, "invalid_record_link_view", "supply a valid viewId, sourceId, expectedFormId and expectedAnchorRevision")
	}
	vars := ctx.Vars()
	link, err := s.storage.CreateRecordLinkFromView(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, link)
}

func (s service) replaceLink(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ReplaceLinkInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "direction", "anchorId", "previousId", "previousRelationId", "replacementId", "expectedConfigRevision")
	})
	if !ok {
		return nil
	}
	if input.ExpectedConfigRevision < 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive project configuration revision")
	}
	vars := ctx.Vars()
	relationID := vars.Get("relationId")
	crossRelation := input.PreviousRelationID != "" && input.PreviousRelationID != relationID
	if (input.Direction != "outbound" && input.Direction != "inbound") ||
		(input.PreviousRelationID != "" && !validIdentifier(input.PreviousRelationID)) ||
		(crossRelation && input.Direction != "inbound") || (!crossRelation && input.PreviousID == input.ReplacementID) ||
		!validIdentifier(input.AnchorID) || !validIdentifier(input.PreviousID) || !validIdentifier(input.ReplacementID) ||
		input.AnchorID == input.PreviousID || input.AnchorID == input.ReplacementID {
		return writeError(ctx, http.StatusBadRequest, "invalid_link_replacement", "supply valid relations, direction and work items for the replacement")
	}
	key, ok := readIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	result, err := s.storage.ReplaceLink(ctx, actor, vars.Get("projectId"), relationID, input, key)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
