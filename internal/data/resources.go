package data

import (
	"context"
	"database/sql"

	"github.com/google/wire"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
)

// Resources shares one pool and transaction manager across a command's graph.
type Resources struct {
	DB     *sql.DB
	Tx     *platformdb.TxManager
	Events *outbox.Service
}

var ResourceSet = wire.NewSet(
	NewDatabase, NewTxManager, outbox.NewService,
	wire.Struct(new(Resources), "*"),
)

func NewDatabase(cfg conf.DatabaseConfig) (*sql.DB, func(), error) {
	db, err := platformdb.Open("pgx", cfg.URL.Value(), platformdb.PoolConfig{
		MaxOpenConns: cfg.MaxOpenConns, MaxIdleConns: cfg.MaxIdleConns,
		ConnMaxLifetime: cfg.ConnMaxLifetime, ConnMaxIdleTime: cfg.ConnMaxIdleTime,
	})
	if err != nil {
		return nil, nil, err
	}
	return db, func() { _ = db.Close() }, nil
}

func NewTxManager(db *sql.DB) *platformdb.TxManager {
	return platformdb.NewTxManager(db)
}

func NewHealthCheck(tx *platformdb.TxManager) func(context.Context) error { return tx.Ping }

// FileSet is initialized after the database readiness check, with its timeout.
var FileSet = wire.NewSet(wire.FieldsOf(new(conf.Config), "FileStore"), NewFileStore, NewFileLimits, wire.Struct(new(files.Client), "Store", "Limits"))

func NewFileStore(ctx context.Context, cfg conf.FileStoreConfig) (filestore.Store, error) {
	if cfg.Driver != "s3" {
		return nil, nil
	}
	return filestore.NewS3(ctx, filestore.S3Config{
		Region:          cfg.S3Region,
		Bucket:          cfg.S3Bucket,
		Endpoint:        cfg.S3Endpoint,
		PublicEndpoint:  cfg.S3PublicEndpoint,
		PathStyle:       cfg.S3PathStyle,
		AccessKeyID:     cfg.S3AccessKeyID.Value(),
		SecretAccessKey: cfg.S3SecretAccessKey.Value(),
		SessionToken:    cfg.S3SessionToken.Value(),
	})
}
