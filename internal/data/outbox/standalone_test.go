package outbox_test

import (
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/data/outbox"
)

func TestGenericEventOriginSQLMatchesExpectedClauses(t *testing.T) {
	for _, column := range []string{"actor_automation_run_id", "actor_cross_space_sync_job_id"} {
		if strings.Contains(outbox.GenericEventOriginSQL, column) {
			t.Errorf("GenericEventOriginSQL references removed column %q", column)
		}
	}
	for _, column := range []string{"audit.actor_kind", "audit.origin_kind", "audit.caused_by_automation_run_id"} {
		if !strings.Contains(outbox.GenericEventOriginSQL, column) {
			t.Errorf("GenericEventOriginSQL missing %q", column)
		}
	}
}

func TestStandaloneRejectsInvalidMetadataBeforeInsert(t *testing.T) {
	// A nil transaction ensures rejected inputs never reach SQL.
	for _, at := range []time.Time{{}, time.Time{}.Add(time.Nanosecond), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if err := outbox.AppendAuditTx(t.Context(), nil, outbox.AuditEntry{OccurredAt: at}); err == nil {
			t.Errorf("accepted audit time %v", at)
		}
	}
	for _, tc := range []struct {
		kind, id string
	}{
		{"", "item/1"},
		{" ", "item/1"},
		{"sample/item", "item/1"},
		{"sample%2Fitem", "item/1"},
		{"sample\n", "item/1"},
		{strings.Repeat("x", 129), "item/1"},
		{"sample", "item/" + strings.Repeat("x", 513)},
		{"sample", " "},
		{"sample", "item\n1"},
		{"sample", "\xff"},
	} {
		message := domainMessage("1")
		message.Subject = tc.id
		if err := outbox.AppendAuditMessageTx(t.Context(), nil, tc.kind, message); err == nil {
			t.Errorf("accepted scope (%q, %q)", tc.kind, tc.id)
		}
	}
}
