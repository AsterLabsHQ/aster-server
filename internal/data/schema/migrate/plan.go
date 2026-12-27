// Package migrate installs one PostgreSQL 17 baseline per application schema.
package migrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"strings"
	"time"
)

const Name = "0001_baseline.sql"

type Plan struct {
	sql              string
	checksum         string
	LockTimeout      time.Duration
	StatementTimeout time.Duration
	Refresh          func(context.Context, *sql.Tx) error
}

func (p Plan) Checksum() string { return p.checksum }

// Embedded keeps the executed SQL and the ledger digest tied to the same bytes.
func Embedded(files fs.FS) (Plan, error) {
	entries, err := fs.ReadDir(files, "migrations")
	if err != nil {
		return Plan{}, err
	}
	if len(entries) != 1 || entries[0].Name() != Name || !entries[0].Type().IsRegular() {
		return Plan{}, errors.New("expected only migrations/" + Name)
	}
	raw, err := fs.ReadFile(files, "migrations/"+Name)
	if err != nil {
		return Plan{}, err
	}
	body := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if strings.TrimSpace(body) == "" {
		return Plan{}, errors.New("empty baseline")
	}
	return Plan{sql: body, checksum: fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}, nil
}

func (p Plan) limits(ctx context.Context) (time.Duration, time.Duration) {
	statement := p.StatementTimeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := max(time.Millisecond, time.Until(deadline))
		if statement == 0 || statement > remaining {
			statement = remaining
		}
	} else if statement == 0 {
		statement = 5 * time.Minute
	}
	// PostgreSQL stores both session limits as signed 32-bit milliseconds.
	// Keep the caller's full deadline across statements.
	statement = min(statement, math.MaxInt32*time.Millisecond)
	return min(p.LockTimeout, statement), statement
}
