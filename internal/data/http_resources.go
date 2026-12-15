package data

import (
	"context"
	"fmt"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/pkg/telemetry"
)

// NewHTTPResources performs the same readiness checks as ones serve. Only
// the CLI constructs event consumers and registers backlog observers.
func NewHTTPResources(cfg conf.Config, tel *telemetry.Provider) (*Resources, func(), error) {
	platformdb.SetDefaultSlowTxThreshold(cfg.Telemetry.SlowQueryThreshold)
	db, closeDB, err := NewDatabase(cfg.Database)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Database.ConnectTimeout)
	defer cancel()
	if _, err := tel.RegisterDBStats(db, string(cfg.Role)); err != nil {
		closeDB()
		return nil, nil, fmt.Errorf("register database metrics: %w", err)
	}
	if err := db.PingContext(ctx); err != nil {
		closeDB()
		return nil, nil, fmt.Errorf("connect postgres: %w", err)
	}
	var service string
	if cfg.Role.Backend() {
		service = string(cfg.Role)
	}
	if err := schema.CheckServiceRuntimeSchema(ctx, db, service); err != nil {
		closeDB()
		return nil, nil, err
	}
	return &Resources{DB: db, Tx: NewTxManager(db)}, closeDB, nil
}

// NewHTTPFileStore belongs only to service graphs that use work item files.
func NewHTTPFileStore(cfg conf.Config) (filestore.Store, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cfg.Database.ConnectTimeout)
	defer cancel()
	return NewFileStore(ctx, cfg.FileStore)
}
