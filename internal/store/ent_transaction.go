package store

import (
	"context"
	"database/sql"
	"errors"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"

	storeent "ones.local/backend/internal/store/ent"
)

// borrowedEntDriver lets Ent write through the transaction owned by the store command.
type borrowedEntDriver struct {
	entsql.Conn
}

func (borrowedEntDriver) Dialect() string { return dialect.Postgres }

func (borrowedEntDriver) Close() error { return nil }

func (d borrowedEntDriver) Tx(ctx context.Context) (dialect.Tx, error) {
	return d.BeginTx(ctx, nil)
}

func (borrowedEntDriver) BeginTx(context.Context, *sql.TxOptions) (dialect.Tx, error) {
	return nil, errors.New("cannot start an Ent transaction on a borrowed store transaction")
}

func entInTransaction(tx *sql.Tx) *storeent.Client {
	return storeent.NewClient(storeent.Driver(borrowedEntDriver{Conn: entsql.Conn{ExecQuerier: tx}}))
}
