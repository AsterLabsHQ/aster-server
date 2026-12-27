package kafkaevents

import (
	"bytes"
	"errors"
	"testing"

	"go.opentelemetry.io/otel/propagation"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

func TestBuildMessageRecord(t *testing.T) {
	const parent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	ctx := propagation.TraceContext{}.Extract(t.Context(), propagation.MapCarrier{
		"traceparent": parent, "tracestate": "vendor=value",
	})
	record := eventbusbiz.Record{
		Key:     "tenant/item/1",
		Headers: map[string]string{"content-type": "application/protobuf", "ce_id": "id", "ce_sequence": "3"},
		Payload: []byte{0x08, 0xff, 0x01},
	}
	digest := record.Digest()
	for _, topic := range []string{"aster.workitem.v1", eventbusbiz.ProjectStreamTopic} {
		got, err := buildMessageRecord(ctx, topic, record)
		if err != nil {
			t.Fatal(err)
		}
		if got.Topic != topic || string(got.Key) != record.Key || !bytes.Equal(got.Value, record.Payload) {
			t.Fatal("topic, key or value changed")
		}
		want := [][2]string{{"ce_id", "id"}, {"ce_sequence", "3"}, {"content-type", "application/protobuf"},
			{"traceparent", parent}, {"tracestate", "vendor=value"}}
		if len(got.Headers) != len(want) {
			t.Fatalf("got %d headers, want %d", len(got.Headers), len(want))
		}
		for i, header := range got.Headers {
			if header.Key != want[i][0] || string(header.Value) != want[i][1] {
				t.Fatalf("unexpected header at index %d", i)
			}
		}
	}
	if record.Digest() != digest {
		t.Fatal("trace injection changed stored headers")
	}
	record.Payload = make([]byte, eventbusbiz.MaxMessageBytes-record.Size()+len(record.Payload))
	if _, err := buildMessageRecord(t.Context(), "aster.workitem.v1", record); err != nil {
		t.Fatal(err)
	}
	if _, err := buildMessageRecord(ctx, "aster.workitem.v1", record); !errors.Is(err, eventbusbiz.ErrMessagePayload) {
		t.Fatalf("expected oversized record after trace injection, got %v", err)
	}
}
