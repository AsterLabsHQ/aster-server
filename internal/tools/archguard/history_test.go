package archguard

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// All mutations belong to an isolated repository, including when this test
// itself is invoked with GIT_DIR pointing to a separate checkout.
func TestMigrationBudgetGitHistory(t *testing.T) {
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(name), "GIT_") {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-b", "main")
	git("config", "user.name", "Architecture Fixture")
	git("config", "user.email", "fixture@example.invalid")
	encode := func(d migrationDebt) []byte {
		t.Helper()
		data, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	commit := func(d migrationDebt) {
		t.Helper()
		writePackageFixture(t, root, debtPath, string(encode(d)))
		git("add", "--", debtPath)
		git("commit", "-m", "fixture budget")
	}
	const a = "src/a.go A alpha Query"
	const b = "src/b.go B alpha Exec"
	const c = "src/c.go C alpha Exec"
	base := migrationDebt{SQL: []string{a, b, c}}
	first := migrationDebt{SQL: []string{a, c}}
	merged := migrationDebt{SQL: []string{c}}
	digest := fmt.Sprintf("%x", sha256.Sum256(encode(base)))
	check := func(name, dir string, d migrationDebt, want string) {
		t.Run(name, func(t *testing.T) {
			err := checkBudgetHistory(t.Context(), dir, d, digest)
			if want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("wanted %q, got %v", want, err)
			} else {
				t.Log(err)
			}
		})
	}
	// The first PR introduces the register. Its side has three ledger
	// versions, while the synthetic merge's first parent has none.
	git("commit", "--allow-empty", "-m", "before V0")
	git("branch", "empty")
	git("switch", "-c", "introduction")
	commit(base)
	git("branch", "v0")
	relocated := migrationDebt{
		SQL:     []string{"dst/a.go A alpha Query", "dst/b.go B alpha Exec", "dst/c.go C alpha Exec"},
		Renames: map[string]string{"src": "dst"},
	}
	commit(relocated)
	reduced := migrationDebt{SQL: relocated.SQL[1:]}
	commit(reduced)
	git("switch", "main")
	git("merge", "--no-ff", "-m", "introduce register", "introduction")
	check("merge_introduction_move_reduce", root, reduced, "")

	mergeFrom := func(branch, parent, side string, result migrationDebt) {
		t.Helper()
		git("switch", "-c", branch, parent)
		git("merge", "--no-ff", "--no-commit", "-s", "ours", side)
		commit(result)
	}
	t.Run("merge_introduction_swap_once", func(t *testing.T) {
		start := migrationDebt{SQL: []string{a, "dst/b.go B alpha Exec"}}
		swapped := migrationDebt{
			SQL:     []string{"dst/a.go A alpha Query", b},
			Renames: map[string]string{"src": "dst", "dst": "src"},
		}
		// Unlike a one-way rename, projecting this mapping onto the same
		// snapshot twice changes the keys and must fail.
		if err := swapped.checkTransition(swapped); err == nil || !strings.Contains(err.Error(), "unmatched site") {
			t.Fatalf("swap failed to distinguish a duplicate projection: %v", err)
		}
		git("switch", "-c", "swap", "empty")
		commit(start)
		commit(swapped)
		git("switch", "-c", "introduce-swap", "empty")
		git("merge", "--no-ff", "-m", "introduce swapped register", "swap")
		seal := fmt.Sprintf("%x", sha256.Sum256(encode(start)))
		if err := checkBudgetHistory(t.Context(), root, swapped, seal); err != nil {
			t.Fatal(err)
		}
	})
	mergeFrom("addition", "empty", "introduction", migrationDebt{SQL: relocated.SQL})
	check("merge_introduction_added_debt", root, migrationDebt{SQL: relocated.SQL}, "unmatched site: dst/a.go")
	further := migrationDebt{SQL: reduced.SQL[1:]}
	mergeFrom("reduction", "empty", "introduction", further)
	check("merge_introduction_reduces_again", root, further, "")
	git("switch", "-c", "wrong-origin", "empty")
	commit(first)
	mergeFrom("wrong", "empty", "wrong-origin", merged)
	check("merge_introduction_wrong_digest", root, merged, "V0 migration budget digest mismatch")

	// Ordinary PRs compare the final snapshot to their latest first parent.
	// The side branch's move must still be reflected after a later reduction.
	mergeFrom("missing-map", "v0", "introduction", reduced)
	check("merge_reduction_missing_net_mapping", root, reduced, "unmatched site: dst/b.go")
	net := reduced
	net.Renames = relocated.Renames
	mergeFrom("move-reduce", "v0", "introduction", net)
	check("merge_move_then_reduce", root, net, "")
	next := migrationDebt{SQL: []string{"next/b.go B alpha Exec", "next/c.go C alpha Exec"}, Renames: map[string]string{"dst": "next"}}
	git("switch", "-c", "another-move")
	commit(next)
	mergeFrom("next-pr", "move-reduce", "another-move", next)
	check("merge_next_pr_moves_again", root, next, "")

	git("switch", "v0")
	git("branch", "line")
	commit(first)
	check("delete", root, first, "")
	check("working_copy_readdition", root, base, "unmatched site")
	git("switch", "line")
	commit(migrationDebt{SQL: []string{b, c}})
	git("switch", "v0")
	// Keep the first parent's tree during the merge, then record the union of
	// the two reductions explicitly, independent of Git's line merge heuristic.
	git("merge", "--no-ff", "--no-commit", "-s", "ours", "line")
	commit(merged)
	check("merge_independent_deletions", root, merged, "")

	moved := migrationDebt{SQL: []string{"dst/c.go C alpha Exec"}, Renames: map[string]string{"src": "dst"}}
	check("uncommitted_move", root, moved, "")
	commit(moved)
	check("committed_move", root, moved, "")
	moved.Renames = nil
	commit(moved)
	check("move_applies_once", root, moved, "")
	check("reverse_without_mapping", root, merged, "unmatched site")

	shallow := t.TempDir()
	git("clone", "--no-local", "--depth=1", root, shallow)
	check("shallow_clone", shallow, moved, "shallow repository")
	restored := migrationDebt{SQL: []string{"dst/a.go A alpha Query", "dst/c.go C alpha Exec"}}
	commit(restored)
	check("committed_readdition", root, restored, "unmatched site")
	commit(moved)
	check("readdition_then_delete", root, moved, "unmatched site")
}

func TestMigrationIntroductionReadError(t *testing.T) {
	readErr := errors.New("cannot read tree")
	for _, broken := range []string{"first", "second"} {
		var git budgetGit = func(args ...string) ([]byte, error) {
			if args[0] == "rev-list" {
				return []byte("merge first second"), nil
			}
			if args[2] == broken {
				return nil, readErr
			}
			return nil, nil // the first parent has no register
		}
		if _, err := git.introductionSource("merge"); !errors.Is(err, readErr) || !strings.Contains(err.Error(), broken) {
			t.Errorf("failed to report unreadable %s parent: %v", broken, err)
		}
	}
}

func TestMigrationRenameGeneration(t *testing.T) {
	root := t.TempDir()
	d := migrationDebt{Renames: map[string]string{"src": "dst"}}
	writePackageFixture(t, root, "move.json", `{"dst":"next"}`)
	if err := d.replaceRenames(root, "move.json"); err != nil || !maps.Equal(d.Renames, map[string]string{"dst": "next"}) {
		t.Fatalf("replace mapping: %v, %v", d.Renames, err)
	}
	if err := d.replaceRenames(root, ""); err != nil || d.Renames != nil {
		t.Fatalf("clear mapping: %v, %v", d.Renames, err)
	}
}
