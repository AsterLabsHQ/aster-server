//go:build wireinject

package main

import (
	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

func wireCatalogs() catalogs {
	panic(wire.Build(authz.Permissions, event.EventCatalog, wire.Struct(new(catalogs), "*")))
}
