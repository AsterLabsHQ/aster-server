package definition

import (
	"net/http"
	"strings"
	"unicode/utf8"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

func (h *Handler) SearchSpacePermissionGroupDepartments(ctx kratoshttp.Context, actor definitionbiz.Actor) error {
	query, err := routeauth.Query(ctx)
	names, partial := query["name"], false
	if search, ok := query["search"]; ok {
		names, partial = search, true
	}
	if err != nil || len(query) != 1 || len(names) != 1 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_organization_department_name", "supply either one department name or one search text")
	}
	name := strings.TrimSpace(names[0])
	if name == "" || strings.ContainsRune(name, 0) || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 120 {
		return h.hooks.WriteError(ctx, http.StatusBadRequest, "invalid_organization_department_name", "department names must contain 1 to 120 characters")
	}
	items, err := h.service.SearchSpacePermissionGroupDepartments(ctx, actor, ctx.Vars().Get("spaceId"),
		definitionbiz.OrganizationDepartmentQuery{Name: name, Partial: partial})
	if err != nil {
		return h.hooks.HandleError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}
