package route

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"

	kratos "github.com/go-kratos/kratos/v3/transport/http"
)

// DecodeJSON keeps raw validation ahead of protobuf binding. When called
// directly in adapter tests there is no HTTP exchange. Both paths reject
// unknown DTO fields and preserve exact decimal tokens.
func DecodeJSON(ctx context.Context, raw []byte, target any) error {
	if transport, ok := ctx.(interface{ BindValidatedJSON([]byte) ([]byte, error) }); ok {
		data, err := transport.BindValidatedJSON(raw)
		if err != nil {
			return err
		}
		raw = data
	}
	typed := json.NewDecoder(bytes.NewReader(raw))
	typed.DisallowUnknownFields()
	typed.UseNumber()
	return typed.Decode(target)
}

// Query retains ParseQuery errors (malformed escapes, semicolons) while
// returning the generated query fields, including repeated parameters.
func Query(ctx kratos.Context) (url.Values, error) {
	if _, err := url.ParseQuery(ctx.Request().URL.RawQuery); err != nil {
		return nil, err
	}
	return ctx.Query(), nil
}
