package archguard

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const migrationDir = "docs/arch/migration"
const debtPath = migrationDir + "/debt.json"

var migrationOutput = flag.String("migration-out", "", "write checked V0 inventories to this repository-relative directory")
var migrationRenames = flag.String("migration-renames", "", "repository-relative JSON prefix map for this inventory generation only")

type migrationDebt struct {
	Imports []string          `json:"importSites"`
	SQL     []string          `json:"sqlSites"`
	Renames map[string]string `json:"renames,omitempty"`
}

// Preserve multiplicity. A removed permission cannot pay for a new one,
// even within the same file, owner or package pair.
func subsetOf(current, previous []string) error {
	available := make(map[string]int, len(previous))
	for _, s := range previous {
		available[s]++
	}
	for _, s := range current {
		if available[s] == 0 {
			return fmt.Errorf("unmatched site: %s", s)
		}
		available[s]--
	}
	return nil
}

func (d migrationDebt) subsetOf(old migrationDebt) error {
	return errors.Join(subsetOf(d.Imports, old.Imports), subsetOf(d.SQL, old.SQL))
}

type budgetGit func(args ...string) ([]byte, error)

// Inspect the actual parents without Git's path history simplification. Only a
// merge that introduced the register from its second parent extends the walk.
func (git budgetGit) introductionSource(rev string) (string, error) {
	line, err := git("rev-list", "--parents", "-n", "1", rev)
	if err != nil {
		return "", fmt.Errorf("read parents of %s: %w", rev, err)
	}
	ids := strings.Fields(string(line))
	if len(ids) != 3 {
		return "", nil
	}
	hasDebt := func(parent string) (bool, error) {
		// An empty listing means the path was absent. A failed command
		// cannot be treated as the beginning of the register.
		entry, err := git("ls-tree", "--full-tree", parent, "--", debtPath)
		if err != nil {
			return false, fmt.Errorf("locate %s at %s: %w", debtPath, parent, err)
		}
		return len(entry) != 0, nil
	}
	if first, err := hasDebt(ids[1]); err != nil || first {
		return "", err
	}
	if second, err := hasDebt(ids[2]); err != nil || !second {
		return "", err
	}
	return ids[2], nil
}

// The digest seals the first snapshot, including before V0 is committed.
func checkBudgetHistory(ctx context.Context, root string, current migrationDebt, initialDigest string) error {
	var git budgetGit = func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = root
		return cmd.Output()
	}
	shallow, err := git("rev-parse", "--is-shallow-repository")
	if err != nil {
		return fmt.Errorf("check migration repository depth: %w", err)
	}
	if strings.TrimSpace(string(shallow)) != "false" {
		return errors.New("shallow repository: migration debt checks require full Git history (fetch-depth: 0)")
	}
	last := current
	for head := "HEAD"; head != ""; {
		log, err := git("log", "--first-parent", "--format=%H", head, "--", debtPath)
		if err != nil {
			return fmt.Errorf("read migration budget history from %s: %w", head, err)
		}
		revisions := strings.Fields(string(log))
		if len(revisions) == 0 {
			break
		}
		for _, rev := range revisions {
			data, err := git("show", rev+":"+debtPath)
			if err != nil {
				return fmt.Errorf("read migration budget at %s: %w", rev, err)
			}
			var old migrationDebt
			if err := json.Unmarshal(data, &old); err != nil {
				return fmt.Errorf("decode migration budget at %s: %w", rev, err)
			}
			// The worktree can equal HEAD, and an introducing merge can
			// equal its second parent. Never project a rename onto itself.
			if reflect.DeepEqual(last, old) {
				continue
			}
			if err := last.checkTransition(old); err != nil {
				return fmt.Errorf("budget exceeds %s: %w", rev, err)
			}
			last = old
		}
		head, err = git.introductionSource(revisions[len(revisions)-1])
		if err != nil {
			return err
		}
	}
	data, err := json.Marshal(last)
	if err != nil {
		return err
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(data)); got != initialDigest {
		return fmt.Errorf("V0 migration budget digest mismatch: %s", got)
	}
	return nil
}

func checkMigration(ctx context.Context, root string) error {
	graph, sites, managed, err := migrationGraph(ctx, root)
	if err != nil {
		return err
	}
	registry, err := checkSQLRegistry(root)
	if err != nil {
		return err
	}
	sql, err := scanSQLPackages(ctx, root, managed, registry)
	if err != nil {
		return err
	}
	debt := migrationDebt{Imports: sites, SQL: sql}
	if *migrationOutput == "" {
		if *migrationRenames != "" {
			return errors.New("-migration-renames requires -migration-out")
		}
		data, err := os.ReadFile(filepath.Join(root, debtPath))
		if err != nil {
			return err
		}
		var registered migrationDebt
		if err := json.Unmarshal(data, &registered); err != nil {
			return err
		}
		if err := debt.subsetOf(registered); err != nil {
			return fmt.Errorf("new migration debt: %w", err)
		}
		if err := registered.subsetOf(debt); err != nil {
			return fmt.Errorf("unused migration permission: %w", err)
		}
		debt.Renames = registered.Renames
	} else if err := debt.replaceRenames(root, *migrationRenames); err != nil {
		return err
	}
	const v0 = "11142502ba3725e6fa36c66b001646d7b854ee307c2e05ef0f6f6c9ec7cbadb4"
	if err := checkBudgetHistory(ctx, root, debt, v0); err != nil {
		return err
	}

	// checkSQLRegistry already reconciled this inventory with the live schema,
	// frozen snapshot and approved changes.
	inventory, err := readSQLRegistry(root, activeTableRegistryPath)
	if err != nil {
		return err
	}
	files, err := migrationCatalogs(root)
	if err != nil {
		return err
	}
	files["packages.json"] = graph
	files["owners.json"] = map[string]any{"tables": inventory.Tables, "functions": inventory.Functions, "triggers": inventory.Triggers}
	files["debt.json"] = debt
	for name, records := range files {
		data, err := json.MarshalIndent(records, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		if *migrationOutput != "" {
			dir := filepath.Join(root, *migrationOutput)
			if err := os.MkdirAll(dir, 0755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, name), data, 0644); err != nil {
				return err
			}
			continue
		}
		path := filepath.Join(migrationDir, name)
		stored, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return err
		}
		if !bytes.Equal(bytes.ReplaceAll(stored, []byte("\r\n"), []byte("\n")), data) {
			return fmt.Errorf("%s differs from the migration inventory", path)
		}
	}
	return nil
}

func TestMigrationBudgetOnlyShrinks(t *testing.T) {
	old := []string{"a", "a", "b"}
	for _, bad := range [][]string{{"a", "a", "a"}, {"a", "b", "c"}, {"c"}} {
		if subsetOf(bad, old) == nil {
			t.Errorf("allowed %q against %q", bad, old)
		}
	}
	if err := subsetOf(old[1:], old); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationSourceCoverage(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"cmd", "internal", "api"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	const src = "internal/kernel/value"
	const rel = src + "/generated.go"
	writePackageFixture(t, root, rel, "//go:build !integration\n\npackage value\nimport _ \"example.org/internal/contracts/name\"\n")
	seen := map[string]bool{}
	if err := checkSourceCoverage(root, seen); err == nil || !strings.Contains(err.Error(), rel) {
		t.Fatalf("missed file: %v", err)
	}
	for _, count := range []int{1, 0} {
		sites, err := importDebt(root, "example.org", src, "imports", []string{"generated.go"}, seen)
		if err != nil || len(sites) != count {
			t.Fatalf("debt %v, %v; want %d", sites, err, count)
		}
	}
	if err := checkSourceCoverage(root, seen); err != nil {
		t.Fatal(err)
	}
}
