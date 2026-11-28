package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) previewProjectPermissions(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.ProjectPermissionPreviewInput](ctx, maxJSONBody, func(raw []byte) error {
		return validateObjectProperties(raw, "memberId", "typeId", "recordId")
	})
	if !ok {
		return nil
	}
	result, err := s.storage.PreviewProjectPermissions(ctx, actor, ctx.Vars().Get("projectId"), input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
