// Package migrate executes an embedded, forward-only PostgreSQL 17 migration chain.
package migrate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Entry identifies the immutable file and its effective schema floor.
type Entry struct {
	Version  int64
	Name     string
	Checksum string
	Minimum  int64
}

type step struct {
	Entry
	sql   string
	index *indexOperation
}

// Plan keeps SQL private. Check runs before any changes to a versioned database.
// Refresh installs pending grants and seeds in the same transaction as the DDL.
type Plan struct {
	steps            []step
	LockTimeout      time.Duration
	StatementTimeout time.Duration
	Check            func(context.Context, *sql.Tx) error
	Refresh          func(context.Context, *sql.Tx) error
}

func (p Plan) History() []Entry {
	entries := make([]Entry, len(p.steps))
	for i, s := range p.steps {
		entries[i] = s.Entry
	}
	return entries
}

var filename = regexp.MustCompile(`^[0-9]{4}_[a-z0-9_]+\.sql$`)

// Embedded loads the complete migrations/ directory of one database.
func Embedded(files embed.FS) (Plan, error) {
	dir, err := fs.Sub(files, "migrations")
	if err != nil {
		return Plan{}, err
	}
	return load(dir)
}

func load(files fs.FS) (Plan, error) {
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		return Plan{}, err
	}
	if len(entries) == 0 {
		return Plan{}, errors.New("empty migration chain")
	}
	var p Plan
	var floor int64
	for i, file := range entries {
		name := file.Name()
		if !file.Type().IsRegular() || !filename.MatchString(name) || !strings.HasPrefix(name, fmt.Sprintf("%04d_", i+1)) {
			return Plan{}, fmt.Errorf("expected migration %04d, found %q", i+1, name)
		}
		raw, err := fs.ReadFile(files, name)
		if err != nil {
			return Plan{}, err
		}
		body := strings.ReplaceAll(string(raw), "\r\n", "\n")
		s := step{Entry: Entry{int64(i + 1), name, fmt.Sprintf("%x", sha256.Sum256([]byte(body))), floor}, sql: body}
		if err := s.header(); err != nil {
			return Plan{}, fmt.Errorf("%s: %w", name, err)
		}
		floor = s.Minimum
		p.steps = append(p.steps, s)
	}
	return p, nil
}

func (s *step) header() error {
	options := map[string]string{}
	body := strings.TrimSpace(s.sql)
	for strings.HasPrefix(body, "--") {
		line, rest, _ := strings.Cut(body, "\n")
		body = strings.TrimSpace(rest)
		directive, ok := strings.CutPrefix(strings.TrimSpace(line[2:]), "aster:")
		if !ok {
			continue
		}
		key, value, ok := strings.Cut(directive, "=")
		if !ok || value == "" || options[key] != "" {
			return fmt.Errorf("invalid or duplicate directive %q", line)
		}
		switch key {
		case "phase", "min-compatible-version", "no-transaction", "index-definition":
		case "template-version":
			if s.Version != 1 || (value != "1" && value != "2") {
				return errors.New("invalid template version")
			}
		default:
			return fmt.Errorf("unknown directive %q", key)
		}
		options[key] = value
	}
	if body == "" || strings.Contains(body, "-- aster:") {
		return errors.New("missing SQL or misplaced migration header")
	}
	minimum := options["min-compatible-version"]
	phase := options["phase"]
	if phase == "" {
		if minimum != "" {
			phase = "contract"
		} else {
			phase = "expand"
		}
	}
	switch phase {
	case "expand":
		if minimum != "" {
			return errors.New("expand must inherit the previous floor")
		}
	case "contract":
		n, err := strconv.ParseInt(minimum, 10, 64)
		if err != nil || n <= s.Minimum || n > s.Version {
			return errors.New("contract must raise min-compatible-version within the applied chain")
		}
		s.Minimum = n
	default:
		return fmt.Errorf("invalid phase %q", phase)
	}
	switch options["no-transaction"] {
	case "true":
		if s.Version == 1 {
			return errors.New("baseline must be transactional")
		}
		op, err := parseIndex(body, options["index-definition"])
		if err != nil {
			return err
		}
		s.index = op
	case "", "false":
		if options["index-definition"] != "" {
			return errors.New("index-definition requires a concurrent migration")
		}
	default:
		return errors.New("invalid no-transaction flag")
	}
	return nil
}
