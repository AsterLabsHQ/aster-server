package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) panoramaWorkloadViewPins(ctx kratoshttp.Context, actor store.Principal) error {
	spaceID := ctx.Vars().Get("spaceId")
	items, err := s.storage.PanoramaWorkloadViewPins(ctx, actor, spaceID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.PanoramaWorkloadViewPin{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.PanoramaWorkloadViewPin]{Items: items})
}

func (s service) pinPanoramaWorkloadView(ctx kratoshttp.Context, actor store.Principal) error {
	viewID := ctx.Vars().Get("viewId")
	if requestHasBody(ctx.Request()) {
		return writeError(ctx, http.StatusBadRequest, "unexpected_request_body", "pinning a workload view takes no request body")
	}
	item, err := s.storage.PinPanoramaWorkloadView(ctx, actor, viewID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, item)
}

func (s service) unpinPanoramaWorkloadView(ctx kratoshttp.Context, actor store.Principal) error {
	viewID := ctx.Vars().Get("viewId")
	if requestHasBody(ctx.Request()) {
		return writeError(ctx, http.StatusBadRequest, "unexpected_request_body", "unpinning a workload view takes no request body")
	}
	if err := s.storage.UnpinPanoramaWorkloadView(ctx, actor, viewID); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
