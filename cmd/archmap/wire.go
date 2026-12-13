//go:build wireinject

package main

import (
	"context"

	"github.com/google/wire"
)

func wireReports(ctx context.Context, repo string) ([]report, func(), error) {
	panic(wire.Build(extractBaseline, newReports))
}
