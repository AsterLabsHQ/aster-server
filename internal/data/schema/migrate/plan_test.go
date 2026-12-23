package migrate

import (
	"context"
	"math"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestMigrationLimitsFollowDeadline(t *testing.T) {
	p := Plan{LockTimeout: 5 * time.Second}
	if lock, stmt := p.limits(t.Context()); lock != p.LockTimeout || stmt != 5*time.Minute {
		t.Fatalf("fallback limits %v, %v", lock, stmt)
	}
	long, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	if lock, stmt := p.limits(long); lock != p.LockTimeout || stmt <= 5*time.Minute || stmt > time.Hour {
		t.Fatalf("long migration limits %v, %v", lock, stmt)
	}
	p.StatementTimeout = time.Minute
	if _, stmt := p.limits(long); stmt != p.StatementTimeout {
		t.Fatalf("explicit statement timeout ignored: %v", stmt)
	}
	short, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if lock, stmt := p.limits(short); lock != stmt || stmt > time.Second || stmt < time.Millisecond {
		t.Fatalf("short migration limits %v, %v", lock, stmt)
	}
}

func TestMigrationLimitsCapPostgresTimeouts(t *testing.T) {
	const maximum = math.MaxInt32 * time.Millisecond
	const long = 720 * time.Hour
	ctx, cancel := context.WithTimeout(t.Context(), long)
	defer cancel()
	p := Plan{LockTimeout: long}
	if lock, stmt := p.limits(ctx); lock != maximum || stmt != maximum {
		t.Fatalf("long deadline limits %v, %v", lock, stmt)
	}
	p.StatementTimeout = long
	p.LockTimeout = time.Second
	if lock, stmt := p.limits(t.Context()); lock != time.Second || stmt != maximum {
		t.Fatalf("explicit limits %v, %v", lock, stmt)
	}
}

func testChain(extra string) fstest.MapFS {
	return fstest.MapFS{"0001_start.sql": {Data: []byte("SELECT 1;")}, "0002_next.sql": {Data: []byte(extra)}}
}

func TestForwardOnly(t *testing.T) {
	for _, name := range []string{"0001_dup.sql", "0003_gap.sql", "002_short.sql", "0002_x.down.sql", "0002_BAD.sql"} {
		files := testChain("SELECT 1;")
		files[name] = files["0002_next.sql"]
		delete(files, "0002_next.sql")
		if _, err := load(files); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	for _, header := range []string{
		"-- aster:phase=contract",
		"-- aster:min-compatible-version=0",
		"-- aster:min-compatible-version=3",
		"-- aster:phase=expand\n-- aster:min-compatible-version=1",
		"-- aster:phase=other",
		"-- aster:phase=expand\n-- aster:phase=expand",
		"-- aster:no-transaction=yes",
		"-- aster:no-transaction=true",
		"-- aster:down=true",
		"SELECT 1;\n-- aster:phase=expand",
		"SELECT 1;\n--aster:no-transaction=true",
		"SELECT 1; --\taster:min-compatible-version=2",
		"SELECT '--aster:phase=expand'; --aster:phase=expand",
		"SELECT $tag$--aster:phase=expand$tag$; --aster:phase=expand",
		"-- aster:no-transaction=true\nCREATE INDEX CONCURRENTLY idx ON t(id);",
	} {
		if _, err := load(testChain(header + "\nSELECT 1;")); err == nil {
			t.Errorf("accepted %q", header)
		}
	}
}

func TestHeaderOnlyRecognizesLeadingLineComments(t *testing.T) {
	for _, script := range []string{
		"SELECT '-- aster:no-transaction=true'; SELECT 2;",
		"SELECT \"-- aster:phase=expand\", 'it''s --aster:phase=contract';",
		`SELECT E'it\'s -- aster:phase=contract';`,
		"DO $tag$ BEGIN\n-- aster:no-transaction=true\nPERFORM 1; END $tag$;",
		"SELECT 1; /* /* nested */ -- aster:no-transaction=true */ SELECT 2;",
		"SELECT 1; -- about aster:no-transaction=true",
	} {
		p, err := load(testChain(script))
		if err != nil || p.steps[1].index != nil {
			t.Errorf("expected ordinary transaction for %q, got %v", script, err)
		}
	}
	const script = "/* header */\n--aster:no-transaction=true\n--\taster:min-compatible-version=2\nCREATE INDEX CONCURRENTLY idx ON t(id);"
	p, err := load(testChain(script))
	if err != nil || p.steps[1].index == nil || p.steps[1].Minimum != 2 {
		t.Fatalf("expected concurrent contract, got %v", err)
	}
}

func TestChainFloorAndDigest(t *testing.T) {
	const script = "-- aster:phase=contract\n-- aster:no-transaction=true\n-- aster:min-compatible-version=2\nCREATE INDEX CONCURRENTLY idx ON t(id);\n"
	var digest string
	for _, body := range []string{script, strings.ReplaceAll(script, "\n", "\r\n")} {
		files := testChain(body)
		files["0003_expand.sql"] = &fstest.MapFile{Data: []byte("-- aster:phase=expand\nSELECT 3;")}
		p, err := load(files)
		if err != nil {
			t.Fatal(err)
		}
		entries := p.History()
		if len(entries) != 3 || entries[0].Minimum != 0 || entries[1].Minimum != 2 || entries[2].Minimum != 2 || p.steps[1].index == nil {
			t.Fatalf("unexpected chain %+v", entries)
		}
		if digest != "" && digest != entries[1].Checksum {
			t.Fatal("line endings changed digest")
		}
		digest = entries[1].Checksum
	}
}
