package workitem

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) ListRecordLinks(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	values, err := routeauth.Query(ctx)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply valid query parameters")
	}
	for key, entries := range values {
		switch key {
		case "direction", "relationId", "viewId", "sourceId":
			if len(entries) != 1 || entries[0] == "" {
				return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_link_query", "supply one nonempty value for "+key)
			}
		case "cursor", "limit":
		default:
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "unknown record link query parameter")
		}
	}
	if !h.validViewSourceQuery(values) || (values.Has("viewId") && (values.Has("direction") || values.Has("relationId"))) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_link_query", "supply viewId and sourceId together, or a direct relation and direction")
	}
	pagination, ok := h.hooks.ReadRecordPageValues(ctx, values, 2048)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	input := workitembiz.RecordLinkQueryInput{
		Direction: values.Get("direction"), RelationID: values.Get("relationId"),
		ViewID: values.Get("viewId"), SourceID: values.Get("sourceId"),
		Limit: pagination.Limit, Cursor: pagination.Cursor,
	}
	vars := ctx.Vars()
	page, err := h.service.ListRecordLinks(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	type endpointSnapshot struct {
		workitembiz.RecordLinkEndpoint
		Revision string `json:"revision"`
	}
	type itemSnapshot struct {
		workitembiz.RecordLinkItem
		Record endpointSnapshot `json:"record"`
	}
	items := make([]itemSnapshot, len(page.Items))
	for i, item := range page.Items {
		items[i] = itemSnapshot{
			RecordLinkItem: item,
			Record:         endpointSnapshot{RecordLinkEndpoint: item.Record, Revision: item.Record.WorkItemRevision},
		}
	}
	return ctx.JSON(http.StatusOK, struct {
		workitembiz.RecordLinkPage
		Items []itemSnapshot `json:"items"`
	}{RecordLinkPage: page, Items: items})
}

func (h *Handler) CreateRecordLinkFromView(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.CreateRecordLinkFromViewInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "viewId", "sourceId", "recordId", "expectedConfigRevision",
			"expectedFormId", "expectedAnchorRevision")
	})
	if !ok {
		return nil
	}
	if !h.hooks.ValidIdentifier(input.ViewID) || !h.hooks.ValidIdentifier(input.SourceID) ||
		!h.hooks.ValidIdentifier(input.ExpectedFormID) || !input.ExpectedAnchorRevision.Valid() {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_record_link_view", "supply a valid viewId, sourceId, expectedFormId and expectedAnchorRevision")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	link, err := h.service.CreateRecordLinkFromView(ctx, actor, vars.Get("projectId"), vars.Get("recordId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, link)
}

func (h *Handler) CreateLink(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.CreateLinkInput](h, ctx, h.hooks.JSONBodyLimit, h.hooks.ValidateObject)
	if !ok {
		return nil
	}
	if !h.hooks.ValidIdentifier(input.RelationID) || !workitembiz.ValidWorkItemID(input.SourceID) || !workitembiz.ValidWorkItemID(input.TargetID) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid relation or record identifier")
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.CreateLink(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func (h *Handler) DeleteLink(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	vars := ctx.Vars()
	input := workitembiz.Link{
		RelationID: vars.Get("relationId"),
		SourceID:   vars.Get("sourceId"),
		TargetID:   vars.Get("targetId"),
	}
	if err := h.service.DeleteLink(ctx, actor, vars.Get("projectId"), input); err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) ReplaceLink(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	input, ok := readJSON[workitembiz.ReplaceLinkInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.hooks.ValidateObjectProperties(raw, "direction", "anchorId", "previousId", "previousRelationId", "replacementId", "expectedConfigRevision")
	})
	if !ok {
		return nil
	}
	if input.ExpectedConfigRevision < 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive project configuration revision")
	}
	vars := ctx.Vars()
	relationID := vars.Get("relationId")
	crossRelation := input.PreviousRelationID != "" && input.PreviousRelationID != relationID
	if (input.Direction != "outbound" && input.Direction != "inbound") ||
		(input.PreviousRelationID != "" && !h.hooks.ValidIdentifier(input.PreviousRelationID)) ||
		(crossRelation && input.Direction != "inbound") || (!crossRelation && input.PreviousID == input.ReplacementID) ||
		!h.hooks.ValidIdentifier(input.AnchorID) || !h.hooks.ValidIdentifier(input.PreviousID) || !h.hooks.ValidIdentifier(input.ReplacementID) ||
		input.AnchorID == input.PreviousID || input.AnchorID == input.ReplacementID {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_link_replacement", "supply valid relations, direction and work items for the replacement")
	}
	key, ok := h.hooks.ReadIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	if ok, err := h.requireService(ctx, actor); !ok {
		return err
	}
	result, err := h.service.ReplaceLink(ctx, actor, vars.Get("projectId"), relationID, input, key)
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
