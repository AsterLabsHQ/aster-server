package api

import (
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) me(ctx kratoshttp.Context, actor store.Principal) error {
	if actor.IsApplication() {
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
	member, err := s.storage.Me(ctx, actor)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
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

func (s service) projectMembers(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.ProjectMembers(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.ProjectMember{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.ProjectMember]{Items: items})
}

func (s service) memberCandidates(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.MemberCandidates(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if items == nil {
		items = []store.Member{}
	}
	return ctx.JSON(http.StatusOK, itemList[store.Member]{Items: items})
}

func (s service) setProjectMember(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSON[struct {
		Role string `json:"role"`
	}](ctx)
	if !ok {
		return nil
	}
	switch input.Role {
	case "admin", "editor", "viewer":
	default:
		return writeError(ctx, http.StatusBadRequest, "invalid_project_role", "role must be admin, editor or viewer")
	}
	vars := ctx.Vars()
	member, err := s.storage.SetProjectMember(ctx, actor, vars.Get("projectId"), vars.Get("memberId"), input.Role)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, member)
}

func (s service) removeProjectMember(ctx kratoshttp.Context, actor store.Principal) error {
	vars := ctx.Vars()
	if err := s.storage.RemoveProjectMember(ctx, actor, vars.Get("projectId"), vars.Get("memberId")); err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	ctx.Response().WriteHeader(http.StatusNoContent)
	return nil
}
