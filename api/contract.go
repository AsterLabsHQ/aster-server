// Package api embeds the public HTTP API contract distributed with the service.
package api

import _ "embed"

//go:embed openapi.yaml
var document string

func OpenAPI() []byte {
	return []byte(document)
}
