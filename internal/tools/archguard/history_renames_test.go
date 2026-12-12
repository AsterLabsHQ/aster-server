package archguard

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// The final register in a PR carries the complete net mapping from its base.
// Never accumulate mappings from previous generations or earlier merges.
func (d *migrationDebt) replaceRenames(root, file string) error {
	var next map[string]string
	if file != "" {
		data, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &next); err != nil {
			return fmt.Errorf("decode migration renames: %w", err)
		}
	}
	d.Renames = next
	return nil
}

// Project the previous register once into the new namespace. A simultaneous
// rename changes package names on both ends of import edges and the source
// file of a SQL call. It cannot change an owner, symbol, method or digest.
func (d migrationDebt) checkTransition(previous migrationDebt) error {
	if len(d.Renames) == 0 {
		return d.subsetOf(previous)
	}

	for from, to := range d.Renames {
		for _, prefix := range []string{from, to} {
			if !fs.ValidPath(prefix) || prefix == "." || strings.ContainsAny(prefix, "\\ \t\r\n:") {
				return fmt.Errorf("invalid migration prefix %q", prefix)
			}
		}
		if from == to {
			return fmt.Errorf("identity migration rename %q", from)
		}
		for other, dest := range d.Renames {
			if from != other && (packageBelow(from, other) || strings.EqualFold(to, dest)) {
				return fmt.Errorf("conflicting migration renames %s -> %s, %s -> %s", from, to, other, dest)
			}
		}
	}

	// Distinct target prefixes can be nested (a module app and a topic app).
	// Check the concrete package mapping, including packages that did not move.
	origins := map[string]string{}
	rename := func(pkg string) (string, error) {
		mapped := pkg
		for from, to := range d.Renames {
			if packageBelow(pkg, from) {
				mapped = to + strings.TrimPrefix(pkg, from)
				break
			}
		}
		key := strings.ToLower(mapped)
		if source, ok := origins[key]; ok && source != pkg {
			return "", fmt.Errorf("migration rename collision: %s and %s -> %s", source, pkg, mapped)
		}
		origins[key] = pkg
		return mapped, nil
	}
	project := func(rows []string, imports bool) ([]string, error) {
		out := make([]string, 0, len(rows))
		for _, site := range rows {
			fields := strings.Split(site, " ")
			if len(fields) < 4 || (imports && len(fields) != 4) {
				return nil, fmt.Errorf("invalid migration site %q", site)
			}
			file := 0
			if imports {
				file = 2
				target, err := rename(fields[3])
				if err != nil {
					return nil, err
				}
				fields[3] = target
			}
			dir, err := rename(path.Dir(fields[file]))
			if err != nil {
				return nil, err
			}
			fields[file] = dir + "/" + path.Base(fields[file])
			out = append(out, strings.Join(fields, " "))
		}
		return out, nil
	}
	imports, err := project(previous.Imports, true)
	if err != nil {
		return err
	}
	sql, err := project(previous.SQL, false)
	if err != nil {
		return err
	}
	return d.subsetOf(migrationDebt{Imports: imports, SQL: sql})
}
