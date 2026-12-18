package cli

import (
	"context"
	"errors"
	"log/slog"

	"github.com/go-kratos/kratos/v3"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/server"
)

// AppBuilder resolves only the HTTP command's dependency graph.
type AppBuilder func(conf.Config, *data.Resources, filestore.Store, *slog.Logger) (*kratos.App, func(), error)

func (r *Runner) serve(cfg conf.Config, resources *data.Resources, store filestore.Store) error {
	app, cleanup, err := r.buildApp(cfg, resources, store, r.logger)
	if err != nil {
		if errors.Is(err, server.ErrTenantAddressMode) {
			return processFailure{operation: "check_tenant_address_mode", cause: err}
		}
		return processFailure{operation: "register_api", cause: err}
	}
	defer cleanup()
	r.logger.LogAttrs(context.Background(), slog.LevelInfo, "process configured", cfg.LogAttrs()...)
	err = app.Run()
	if err != nil && cfg.Serve.InlineWorkflowJobs {
		// Run may return before Kratos calls BeforeStop, e.g. if binding fails.
		// Surface the inline drain result before the outer command closes its DB.
		return errors.Join(err, app.Stop())
	}
	return err
}
