package cli

import (
	"context"
	"database/sql"

	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/data"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/internal/data/search"
	searchtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/search"
)

// SchemaSet keeps bootstrap hooks separate from normal request processing.
var SchemaSet = wire.NewSet(
	wire.FieldsOf(new(*data.Resources), "DB"),
	search.Writer, NewSchemaCommands,
)

type SchemaCommands struct {
	db        *sql.DB
	documents searchtx.Writer
}

func NewSchemaCommands(db *sql.DB, documents searchtx.Writer) *SchemaCommands {
	return &SchemaCommands{db: db, documents: documents}
}

func (c *SchemaCommands) Migrate(ctx context.Context, recovery int64, confirmedOID uint32) error {
	if recovery != 0 {
		return schema.RecoverIndex(ctx, c.db, recovery, confirmedOID)
	}
	return schema.Migrate(ctx, c.db, planning.SeedBuiltinHolidayCalendars)
}

// SeedDemo writes the demo and both search projections in a single transaction.
func (c *SchemaCommands) SeedDemo(ctx context.Context, singleTenant bool) error {
	seed := schema.SeedDemo
	if singleTenant {
		seed = schema.SeedDemoForSingleTenant
	}
	return seed(ctx, c.db,
		func(ctx context.Context, tx *sql.Tx) error {
			return c.documents.SeedDemoRecordDocuments(ctx, tx, schema.DemoTenantID, schema.DemoProjectID)
		},
		func(ctx context.Context, tx *sql.Tx) error {
			return c.documents.SeedDemoCatalogDocuments(ctx, tx, schema.DemoTenantID, schema.DemoProjectID)
		},
	)
}
