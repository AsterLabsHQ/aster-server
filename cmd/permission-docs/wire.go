//go:build wireinject

package main

import (
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/server"
)

func wireDocuments() (documents, error) {
	panic(wire.Build(server.AuthorizationDocument, server.GatewayCatalog, wire.Struct(new(documents), "*")))
}
