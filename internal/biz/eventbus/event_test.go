package eventbus

import (
	"strings"
	"testing"
	"time"
)

func TestEventScopeKind(t *testing.T) {
	event := Event{EventID: "event-1", TenantID: "tenant", ScopeID: "item/1", Type: "item.created",
		SchemaVersion: 1, Sequence: 1, OccurredAt: time.Unix(1, 0)}
	for _, kind := range []string{ProjectScope, SpaceScope, "sample", "asset.file"} {
		event.ScopeKind = kind
		if err := event.Validate(); err != nil {
			t.Fatalf("scope %q: %v", kind, err)
		}
		if got := event.Key(); got != "tenant/"+kind+"/item%2F1" {
			t.Fatalf("scope %q: key = %q", kind, got)
		}
	}
	for _, kind := range []string{"", " ", "sample/item", "sample%2Fitem", "sample\n", strings.Repeat("x", 129)} {
		event.ScopeKind = kind
		if event.Validate() == nil {
			t.Errorf("accepted scope %q", kind)
		}
	}
}
