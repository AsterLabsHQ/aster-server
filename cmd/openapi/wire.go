//go:build wireinject

package main

import (
	"github.com/google/wire"
	"google.golang.org/protobuf/reflect/protoregistry"

	// Load exactly the packages used by the HTTP registration table.
	_ "github.com/AsterLabsHQ/aster-server/internal/service/protohttp"
)

func wireRegistry() *protoregistry.Files {
	panic(wire.Build(wire.Value(protoregistry.GlobalFiles)))
}
