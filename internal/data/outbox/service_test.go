package outbox_test

import (
	"errors"
	"os"
	"testing"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) {
	os.Exit(pgfixture.Run(m))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestServiceRejectsNilDB(t *testing.T) {
	ctx := t.Context()
	svc := outbox.NewService(nil)

	if _, err := svc.LeaseMessageRelay(ctx); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("LeaseMessageRelay(nil) = %v, want ErrNilDB", err)
	}
	if _, err := svc.CompleteMessageRelay(ctx, eventbusbiz.MessageLease{}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("CompleteMessageRelay(nil) = %v, want ErrNilDB", err)
	}
	if _, err := svc.RetryMessageRelay(ctx, eventbusbiz.MessageLease{}); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("RetryMessageRelay(nil) = %v, want ErrNilDB", err)
	}
	if _, err := svc.BlockMessageRelay(ctx, eventbusbiz.MessageLease{}, "invalid_metadata"); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("BlockMessageRelay(nil) = %v, want ErrNilDB", err)
	}
	if _, err := svc.EventBacklogSnapshot(ctx); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("EventBacklogSnapshot(nil) = %v, want ErrNilDB", err)
	}
}
