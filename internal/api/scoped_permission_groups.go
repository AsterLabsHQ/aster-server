package api

import (
	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func readPermissionGroupJSON(ctx kratoshttp.Context, target any) bool {
	return readJSONInto(ctx, maxRecordValueJSONBody, validateConfigurationJSON, target)
}

func (s service) projectPermissionGroups(ctx kratoshttp.Context, actor store.Principal) error {
	items, err := s.storage.ProjectPermissionGroups(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return listItems(ctx, items)
}
