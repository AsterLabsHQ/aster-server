package workitem

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

type recordRelatedViewAttachInput struct {
	Items           []workitembiz.RelatedViewAttachTarget       `json:"items"`
	LocalGuard      *workitembiz.RecordLinkViewAttachGuard      `json:"localGuard,omitempty"`
	CrossSpaceGuard *crossspacemodel.CrossSpaceRelatedViewGuard `json:"crossSpaceGuard,omitempty"`
	PreviewHash     string                                      `json:"previewHash,omitempty"`
}

type recordRelatedViewAttachment struct {
	workitembiz.RelatedViewAttachTarget
	RelationID string `json:"relationId"`
	LinkID     string `json:"linkId,omitempty"`
}

type recordRelatedViewAttachments struct {
	ViewID   string                        `json:"viewId"`
	SourceID string                        `json:"sourceId"`
	Items    []recordRelatedViewAttachment `json:"items"`
}

func (h *Handler) AttachRecordRelatedViewItems(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.processRecordRelatedViewAttachments(ctx, actor, false)
}

func (h *Handler) PreviewRecordRelatedViewAttach(ctx kratoshttp.Context, actor workitembiz.Actor) error {
	return h.processRecordRelatedViewAttachments(ctx, actor, true)
}

func (h *Handler) processRecordRelatedViewAttachments(ctx kratoshttp.Context, actor workitembiz.Actor, preview bool) error {
	if ctx.Request().URL.RawQuery != "" {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_query", "supply attachment options in the request body")
	}
	vars := ctx.Vars()
	project, record, view, source := vars.Get("projectId"), vars.Get("recordId"), vars.Get("viewId"), vars.Get("viewSourceId")
	if !h.hooks.ValidIdentifier(project) || !workitembiz.ValidWorkItemID(record) || !h.hooks.ValidIdentifier(view) || !h.hooks.ValidIdentifier(source) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_identifier", "supply valid project, record, view and source identifiers")
	}
	input, ok := readJSON[recordRelatedViewAttachInput](h, ctx, h.hooks.JSONBodyLimit, func(raw []byte) error {
		return h.validateRecordRelatedViewAttachJSON(raw, !preview)
	})
	if !ok {
		return nil
	}
	if (input.LocalGuard == nil) == (input.CrossSpaceGuard == nil) {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_related_view_attach_guard", "supply one guard matching the selected source")
	}
	ids, err := h.validateRelatedViewAttachTargets(input.Items, project, record, input.LocalGuard != nil)
	if err != nil {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_related_view_attach_targets", err.Error())
	}
	result := recordRelatedViewAttachments{ViewID: view, SourceID: source, Items: make([]recordRelatedViewAttachment, len(input.Items))}
	if guard := input.LocalGuard; guard != nil {
		guard.ViewID, guard.SourceID = view, source
		if guard.ExpectedConfigRevision < 1 || !guard.ExpectedAnchorRevision.Valid() || !h.hooks.ValidIdentifier(guard.ExpectedFormID) {
			return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_related_view_attach_guard", "supply current configuration, form and record revisions")
		}
		if ok, err := h.requireService(ctx, actor); !ok {
			return err
		}
		if preview {
			plan, err := h.service.PreviewLocalRelatedViewAttach(ctx, actor, project, record, *guard, ids)
			if err != nil {
				return h.hooks.HandleError(ctx, actor.RequestID, err)
			}
			return ctx.JSON(http.StatusOK, plan)
		}
		var links []workitembiz.Link
		if input.PreviewHash == "" {
			links, err = h.service.BatchCreateRecordLinksFromView(ctx, actor, project, record, *guard, ids)
		} else {
			links, err = h.service.ConfirmLocalRelatedViewAttach(ctx, actor, project, record, *guard, ids, input.PreviewHash)
		}
		if err != nil {
			return h.hooks.HandleError(ctx, actor.RequestID, err)
		}
		for i, link := range links {
			result.Items[i] = recordRelatedViewAttachment{RelatedViewAttachTarget: input.Items[i], RelationID: link.RelationID}
		}
	} else {
		guard := input.CrossSpaceGuard
		guard.ViewID, guard.SourceID = view, source
		if err := guard.Validate(); err != nil {
			return h.hooks.HandleError(ctx, actor.RequestID, err)
		}
		if h.hooks.CrossSpaceAttach == nil {
			return h.hooks.HandleError(ctx, actor.RequestID, errors.New("cross-space HTTP service not configured"))
		}
		if preview {
			plan, err := h.hooks.CrossSpaceAttach.Preview(ctx, actor, project, record, *guard, input.Items)
			if err != nil {
				return h.hooks.HandleError(ctx, actor.RequestID, err)
			}
			return ctx.JSON(http.StatusOK, plan)
		}
		links, err := h.hooks.CrossSpaceAttach.Attach(ctx, actor, project, record, *guard, input.Items, input.PreviewHash)
		if err != nil {
			return h.hooks.HandleError(ctx, actor.RequestID, err)
		}
		for i, link := range links {
			result.Items[i] = recordRelatedViewAttachment{RelatedViewAttachTarget: input.Items[i], RelationID: link.RelationID, LinkID: link.ID}
		}
	}
	return ctx.JSON(http.StatusOK, result)
}

func (h *Handler) validateRelatedViewAttachTargets(items []workitembiz.RelatedViewAttachTarget, projectID, recordID string, local bool) ([]string, error) {
	if len(items) < 1 || len(items) > workitembiz.MaxRelatedViewAttachTargets {
		return nil, errors.New("select between one and twenty work items")
	}
	seen := make(map[workitembiz.RelatedViewAttachTarget]bool, len(items))
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if !h.hooks.ValidIdentifier(item.ProjectID) || !workitembiz.ValidWorkItemID(item.RecordID) || seen[item] ||
			(local != (item.ProjectID == projectID)) || (local && item.RecordID == recordID) {
			return nil, errors.New("select distinct work items in projects allowed by the chosen source")
		}
		seen[item] = true
		ids = append(ids, item.RecordID)
	}
	return ids, nil
}

func (h *Handler) validateRecordRelatedViewAttachJSON(raw []byte, allowHash bool) error {
	return h.hooks.ValidateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "previewHash":
			var hash string
			if !allowHash || json.Unmarshal(value, &hash) != nil || !h.hooks.ValidRecordPlanPreviewHash(hash) {
				return errors.New("invalid attachment preview hash")
			}
			return nil
		case "localGuard":
			return h.hooks.ValidateObjectProperties(value, "expectedConfigRevision", "expectedFormId", "expectedAnchorRevision")
		case "crossSpaceGuard":
			return h.hooks.ValidateObjectProperties(value, "snapshot", "expectedConfigRevision", "expectedCrossSpaceFieldBindingsRevision", "expectedRelationRevision")
		case "items":
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil {
				return err
			}
			for _, item := range items {
				if err := h.hooks.ValidateObjectProperties(item, "projectId", "recordId"); err != nil {
					return err
				}
			}
			return nil
		default:
			return errors.New("unknown related view attachment property")
		}
	})
}
