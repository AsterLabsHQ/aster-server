package store_test

import (
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestCloneConnConfigPreservesCredentialsTLSAndParams(t *testing.T) {
	t.Run("reserved characters in user and password with TLS and runtime params", func(t *testing.T) {
		rawPass := `p@ss:w/rd?a=1#b%20&c!`
		rawUser := `ones+admin@test`
		dsn := "postgres://" + url.UserPassword(rawUser, rawPass).String() +
			"@db.internal.test:5433/orig_db?sslmode=verify-full&application_name=ones_probe&connect_timeout=7&statement_timeout=15000"
		base, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("parse complex DSN: %v", err)
		}
		cloned := cloneConnConfigForDatabase(base, "ones_t_clone_1", `"ones_app_1"`, nil)

		if cloned.Database != "ones_t_clone_1" {
			t.Fatalf("database = %q, want ones_t_clone_1", cloned.Database)
		}
		if base.Database != "orig_db" {
			t.Fatalf("base config mutated: database = %q", base.Database)
		}
		if cloned.User != rawUser || cloned.Password != rawPass {
			t.Fatalf("credentials corrupted: user=%q password=%q", cloned.User, cloned.Password)
		}
		if cloned.Host != "db.internal.test" || cloned.Port != 5433 {
			t.Fatalf("host/port corrupted: %s:%d", cloned.Host, cloned.Port)
		}
		if cloned.TLSConfig == nil || cloned.TLSConfig.ServerName != "db.internal.test" {
			t.Fatalf("TLS verify-full config lost: %+v", cloned.TLSConfig)
		}
		if cloned.ConnectTimeout != 7*time.Second {
			t.Fatalf("connect_timeout lost: %v", cloned.ConnectTimeout)
		}
		if cloned.RuntimeParams["application_name"] != "ones_probe" || cloned.RuntimeParams["statement_timeout"] != "15000" {
			t.Fatalf("runtime params lost: %+v", cloned.RuntimeParams)
		}
		if cloned.RuntimeParams["search_path"] != `"ones_app_1"` {
			t.Fatalf("search_path = %q", cloned.RuntimeParams["search_path"])
		}
		if _, leaked := base.RuntimeParams["search_path"]; leaked {
			t.Fatalf("base RuntimeParams mutated with search_path")
		}
	})

	t.Run("IPv6 and multi-host fallbacks preserved", func(t *testing.T) {
		dsn := "postgres://ones:secret@[::1]:5432,[::1]:5433/orig_db?sslmode=disable&target_session_attrs=read-write"
		base, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("parse IPv6 multi-host DSN: %v", err)
		}
		cloned := cloneConnConfigForDatabase(base, "ones_t_clone_2", `"ones_app_2"`, nil)
		if cloned.Host != "::1" || cloned.Port != 5432 || cloned.Database != "ones_t_clone_2" {
			t.Fatalf("IPv6 primary corrupted: host=%q port=%d db=%q", cloned.Host, cloned.Port, cloned.Database)
		}
		if len(cloned.Fallbacks) == 0 || cloned.Fallbacks[0].Host != "::1" || cloned.Fallbacks[0].Port != 5433 {
			t.Fatalf("multi-host fallbacks lost: %+v", cloned.Fallbacks)
		}
	})

	t.Run("Unix socket host preserved", func(t *testing.T) {
		dsn := "host=/var/run/postgresql user=ones password='a b=c' dbname=orig_db sslmode=disable"
		base, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("parse unix socket DSN: %v", err)
		}
		cloned := cloneConnConfigForDatabase(base, "ones_t_clone_3", "", nil)
		if cloned.Host != "/var/run/postgresql" || cloned.Password != "a b=c" || cloned.Database != "ones_t_clone_3" {
			t.Fatalf("unix socket config corrupted: host=%q pass=%q db=%q", cloned.Host, cloned.Password, cloned.Database)
		}
		if _, has := cloned.RuntimeParams["search_path"]; has {
			t.Fatalf("expected empty search_path to clear search_path param")
		}
	})
}

func TestFinalizeTestMainExitCodeReflectsCleanupFailure(t *testing.T) {
	if got := finalizeTestMainExitCode(0, nil, nil); got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
	if got := finalizeTestMainExitCode(0, errors.New("drop failed"), nil); got != 1 {
		t.Fatalf("got %d, want 1 when cleanup fails", got)
	}
	if got := finalizeTestMainExitCode(2, errors.New("drop failed"), nil); got != 2 {
		t.Fatalf("got %d, want original non-zero exit code 2 preserved", got)
	}
}
