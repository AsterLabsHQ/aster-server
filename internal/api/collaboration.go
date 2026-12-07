package api

import (
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) applicationIdentity(ctx kratoshttp.Context, actor store.Principal) error {
	bearer, err := actor.InstallationBearer()
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	identity, err := s.openPlatform.ApplicationIdentity(ctx, bearer)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, identity)
}

func (s service) myWork(ctx kratoshttp.Context, actor store.Principal) error {
	values := ctx.Request().URL.Query()
	input := store.MyWorkQuery{Limit: 50, Cursor: values.Get("cursor")}
	if len(values["limit"]) > 1 || len(values["cursor"]) > 1 || len(input.Cursor) > 512 {
		return writeError(ctx, http.StatusBadRequest, "invalid_query", "supply a single limit and cursor")
	}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return writeError(ctx, http.StatusBadRequest, "invalid_limit", "limit must be between 1 and 100")
		}
		input.Limit = limit
	}
	page, err := s.storage.MyWork(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if page.Items == nil {
		page.Items = []store.MyWorkItem{}
	}
	return ctx.JSON(http.StatusOK, page)
}

type itemList[T any] struct {
	Items []T `json:"items"`
}
