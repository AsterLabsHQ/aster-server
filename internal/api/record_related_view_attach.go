package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

type recordRelatedViewAttachInput struct {
	Items           []store.RelatedViewAttachTarget   `json:"items"`
	LocalGuard      *store.RecordLinkViewAttachGuard  `json:"localGuard,omitempty"`
	CrossSpaceGuard *store.CrossSpaceRelatedViewGuard `json:"crossSpaceGuard,omitempty"`
	PreviewHash     string                            `json:"previewHash,omitempty"`
}

type recordRelatedViewAttachment struct {
	store.RelatedViewAttachTarget
	RelationID string `json:"relationId"`
	LinkID     string `json:"linkId,omitempty"`
}

type recordRelatedViewAttachments struct {
	ViewID   string                        `json:"viewId"`
	SourceID string                        `json:"sourceId"`
	Items    []recordRelatedViewAttachment `json:"items"`
}

func (s service) attachRecordRelatedViewItems(ctx kratoshttp.Context, actor store.Principal) error {
	return s.processRecordRelatedViewAttachments(ctx, actor, false)
}

func (s service) previewRecordRelatedViewAttach(ctx kratoshttp.Context, actor store.Principal) error {
	return s.processRecordRelatedViewAttachments(ctx, actor, true)
}

func (s service) processRecordRelatedViewAttachments(ctx kratoshttp.Context, actor store.Principal, preview bool) error {
	if ctx.Request().URL.RawQuery != "" {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply attachment options in the request body")
	}
	vars := ctx.Vars()
	project, record, view, source := vars.Get("projectId"), vars.Get("recordId"), vars.Get("viewId"), vars.Get("viewSourceId")
	if !validIdentifier(project) || !store.ValidWorkItemID(record) || !validIdentifier(view) || !validIdentifier(source) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply valid project, record, view and source identifiers")
	}
	input, ok := readJSONWithValidator[recordRelatedViewAttachInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateRecordRelatedViewAttachJSON(raw, !preview)
	})
	if !ok {
		return nil
	}
	if (input.LocalGuard == nil) == (input.CrossSpaceGuard == nil) {
		return writeError(ctx, http.StatusBadRequest, "invalid_related_view_attach_guard", "supply one guard matching the selected source")
	}
	ids, err := validateRelatedViewAttachTargets(input.Items, project, record, input.LocalGuard != nil)
	if err != nil {
		return writeError(ctx, http.StatusBadRequest, "invalid_related_view_attach_targets", err.Error())
	}
	result := recordRelatedViewAttachments{ViewID: view, SourceID: source, Items: make([]recordRelatedViewAttachment, len(input.Items))}
	if guard := input.LocalGuard; guard != nil {
		guard.ViewID, guard.SourceID = view, source
		if guard.ExpectedConfigRevision < 1 || !guard.ExpectedAnchorRevision.Valid() || !validIdentifier(guard.ExpectedFormID) {
			return writeError(ctx, http.StatusBadRequest, "invalid_related_view_attach_guard", "supply current configuration, form and record revisions")
		}
		if preview {
			plan, err := s.storage.PreviewLocalRelatedViewAttach(ctx, actor, project, record, *guard, ids)
			if err != nil {
				return s.storeError(ctx, actor.RequestID, err)
			}
			return ctx.JSON(http.StatusOK, plan)
		}
		var links []store.Link
		var err error
		if input.PreviewHash == "" {
			links, err = s.storage.BatchCreateRecordLinksFromView(ctx, actor, project, record, *guard, ids)
		} else {
			links, err = s.storage.ConfirmLocalRelatedViewAttach(ctx, actor, project, record, *guard, ids, input.PreviewHash)
		}
		if err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		for i, link := range links {
			result.Items[i] = recordRelatedViewAttachment{RelatedViewAttachTarget: input.Items[i], RelationID: link.RelationID}
		}
	} else {
		guard := input.CrossSpaceGuard
		guard.ViewID, guard.SourceID = view, source
		if err := guard.Validate(); err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		subject, err := actor.AuthorizationSubject()
		if err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		credentialContext, err := crossSpaceAuthenticatedContext(ctx, actor, subject)
		if err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		if s.crossSpace == nil {
			return s.storeError(ctx, actor.RequestID, errors.New("cross-space HTTP service not configured"))
		}
		if preview {
			plan, err := s.crossSpace.PreviewCrossSpaceRelatedViewAttach(credentialContext, subject, actor.RequestID, project, record, *guard, input.Items)
			if err != nil {
				return s.storeError(ctx, actor.RequestID, err)
			}
			return ctx.JSON(http.StatusOK, plan)
		}
		var links []store.CrossSpaceRecordLink
		if input.PreviewHash == "" {
			links, err = s.crossSpace.BatchCreateCrossSpaceLinksFromView(credentialContext, subject, actor.RequestID, project, record, *guard, input.Items)
		} else {
			links, err = s.crossSpace.ConfirmCrossSpaceRelatedViewAttach(credentialContext, subject, actor.RequestID, project, record, *guard, input.Items, input.PreviewHash)
		}
		if err != nil {
			return s.storeError(ctx, actor.RequestID, err)
		}
		for i, link := range links {
			result.Items[i] = recordRelatedViewAttachment{RelatedViewAttachTarget: input.Items[i], RelationID: link.RelationID, LinkID: link.ID}
		}
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateRelatedViewAttachTargets(items []store.RelatedViewAttachTarget, projectID, recordID string, local bool) ([]string, error) {
	if len(items) < 1 || len(items) > store.MaxRelatedViewAttachTargets {
		return nil, errors.New("select between one and twenty work items")
	}
	seen := make(map[store.RelatedViewAttachTarget]bool, len(items))
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if !validIdentifier(item.ProjectID) || !store.ValidWorkItemID(item.RecordID) || seen[item] ||
			(local != (item.ProjectID == projectID)) || (local && item.RecordID == recordID) {
			return nil, errors.New("select distinct work items in projects allowed by the chosen source")
		}
		seen[item] = true
		ids = append(ids, item.RecordID)
	}
	return ids, nil
}

func validateRecordRelatedViewAttachJSON(raw []byte, allowHash bool) error {
	return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "previewHash":
			var hash string
			if !allowHash || json.Unmarshal(value, &hash) != nil || !validRecordPlanPreviewHash(hash) {
				return errors.New("invalid attachment preview hash")
			}
			return nil
		case "localGuard":
			return validateObjectProperties(value, "expectedConfigRevision", "expectedFormId", "expectedAnchorRevision")
		case "crossSpaceGuard":
			return validateObjectProperties(value, "snapshot", "expectedConfigRevision", "expectedCrossSpaceFieldBindingsRevision", "expectedRelationRevision")
		case "items":
			var items []json.RawMessage
			if err := json.Unmarshal(value, &items); err != nil {
				return err
			}
			for _, item := range items {
				if err := validateObjectProperties(item, "projectId", "recordId"); err != nil {
					return err
				}
			}
			return nil
		default:
			return errors.New("unknown related view attachment property")
		}
	})
}
