//go:build wireinject

package main

import (
	"context"

	"github.com/google/wire"
)

func wireReports(ctx context.Context) []report {
	panic(wire.Build(newReports))
}
