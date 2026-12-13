package crossspace

import (
	"context"
	"database/sql"
	"encoding/json"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
)

// Hooks runs cross-space event and command handlers in the caller's transaction.
type Hooks struct {
	OnProjectEvent func(context.Context, *sql.Tx, crossspacemodel.Event, json.RawMessage, []crossspacemodel.EventFieldChange) error
	Writer         Writer
}

// Writer applies cross-space commands using the caller's transaction.
type Writer struct {
	ReplaceFieldBindings func(context.Context, *sql.Tx, crossspacemodel.Actor, string, crossspacemodel.ProjectCrossSpaceFieldBindings) error
	WriteInitialLinks    func(context.Context, *sql.Tx, crossspacemodel.Actor, crossspacemodel.InitialLinksInput) error
}

type hooksKey struct{}

func WithHooks(ctx context.Context, hooks Hooks) context.Context {
	return context.WithValue(ctx, hooksKey{}, hooks)
}

func HooksFrom(ctx context.Context) Hooks {
	hooks, _ := ctx.Value(hooksKey{}).(Hooks)
	return hooks
}
