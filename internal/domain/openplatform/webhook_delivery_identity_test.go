package openplatform

import "testing"

func TestWebhookDeliveryIdentity(t *testing.T) {
	const want = "82e96fff-f233-5c11-874c-0e70e4edf522"
	if got := webhookDeliveryID("tenant-a", "sub-a", "event-a"); got != want {
		t.Fatalf("delivery identity changed: got %q, want %q", got, want)
	}
	for _, other := range []string{
		webhookDeliveryID("tenant-b", "sub-a", "event-a"),
		webhookDeliveryID("tenant-a", "sub-b", "event-a"),
		webhookDeliveryID("tenant-a", "sub-a", "event-b"),
	} {
		if other == want {
			t.Fatal("different delivery scopes shared an identity")
		}
	}
}
