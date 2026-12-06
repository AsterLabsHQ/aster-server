package definition

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
)

func readJSON[T any](h *Handler, ctx kratoshttp.Context) (T, bool) {
	return readJSONWithValidator[T](h, ctx, h.hooks.JSONBodyLimit, h.hooks.ValidateObject)
}

func readJSONWithValidator[T any](h *Handler, ctx kratoshttp.Context, limit int64, validate func([]byte) error) (T, bool) {
	var input T
	if !h.hooks.ReadJSON(ctx, limit, validate, &input) {
		var zero T
		return zero, false
	}
	return input, true
}

func listItems[T any](ctx kratoshttp.Context, items []T) error {
	if items == nil {
		items = []T{}
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []T `json:"items"`
	}{Items: items})
}
