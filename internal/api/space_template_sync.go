package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) spaceTemplateSyncLinks(ctx kratoshttp.Context, actor store.Principal) error {
	spaceID := ctx.Vars().Get("spaceId")
	if !validIdentifier(spaceID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply a valid space identifier")
	}
	items, err := s.storage.SpaceTemplateSyncLinks(ctx, actor, spaceID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.SpaceTemplateSyncLink{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.SpaceTemplateSyncLink]{Items: items})
}

func (s service) detachSpaceTemplateSyncLink(ctx kratoshttp.Context, actor store.Principal) error {
	spaceID, linkID := ctx.Vars().Get("spaceId"), ctx.Vars().Get("linkId")
	if !validIdentifier(spaceID) || !validIdentifier(linkID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "supply valid space and configuration link identifiers")
	}
	link, err := s.storage.DetachSpaceTemplateSyncLink(ctx, actor, spaceID, linkID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, link)
}
