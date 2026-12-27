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
		t.Fatalf("default limits %v, %v", lock, stmt)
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

func TestSingleBaseline(t *testing.T) {
	const file = "migrations/" + Name
	const body = "CREATE TABLE item(id text);\n"
	for _, files := range []fstest.MapFS{
		{}, {file: {}}, {"migrations/unexpected.sql": {Data: []byte(body)}},
		{file: {Data: []byte(body)}, "migrations/extra.sql": {Data: []byte(body)}},
	} {
		if _, err := Embedded(files); err == nil {
			t.Error("accepted an invalid baseline directory")
		}
	}
	var checksum string
	for _, source := range []string{body, strings.ReplaceAll(body, "\n", "\r\n")} {
		plan, err := Embedded(fstest.MapFS{file: {Data: []byte(source)}})
		if err != nil {
			t.Fatal(err)
		}
		if plan.sql != body || plan.Checksum() == "" || checksum != "" && plan.Checksum() != checksum {
			t.Fatal("baseline must use LF for execution and hashing")
		}
		checksum = plan.Checksum()
	}
}
