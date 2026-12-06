package api

import (
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) searchSpacePermissionGroupDepartments(ctx kratoshttp.Context, actor store.Principal) error {
	query, err := url.ParseQuery(ctx.Request().URL.RawQuery)
	names := query["name"]
	if err != nil || len(query) != 1 || len(names) != 1 {
		return writeError(ctx, http.StatusBadRequest, "invalid_organization_department_name", "supply exactly one department name")
	}
	name := strings.TrimSpace(names[0])
	if name == "" || strings.ContainsRune(name, 0) || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 120 {
		return writeError(ctx, http.StatusBadRequest, "invalid_organization_department_name", "department names must contain 1 to 120 characters")
	}
	items, err := s.storage.SearchSpacePermissionGroupDepartments(ctx, actor, ctx.Vars().Get("spaceId"), name)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return spaceItems(ctx, items)
}
