package kafkaevents

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"ones.local/backend/internal/eventbus"
)

func TestProjectKafkaRecord(t *testing.T) {
	source := eventbus.BrokerSource{ClusterID: "test-cluster", TopicID: "d268e0ac-14ae-454e-b65e-8dcd5b934040",
		Topic: "ones-events", GroupID: "ones-test-group"}
	event := eventbus.Event{EventID: "event-1", TenantID: "tenant", ScopeKind: eventbus.ProjectScope,
		ScopeID: "project", Type: "work_item.node_completed", SchemaVersion: 1,
		Sequence: 9, OccurredAt: time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)}
	payload, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	wrongDecode := append(append([]byte(nil), payload...), []byte(" null")...)
	unknownPayload := append(append([]byte(nil), payload[:len(payload)-1]...), []byte(`,"data":{"field":"private"}}`)...)
	retry := errors.New("temporary projection error")
	for _, test := range []struct {
		name            string
		key             string
		payload         []byte
		inputQuarantine string
		appliedReason   string
		applyErr        error
	}{
		{name: "valid metadata", key: event.Key(), payload: payload},
		{name: "incorrect partition key", key: "other", payload: payload, inputQuarantine: "invalid_key", appliedReason: "invalid_key"},
		{name: "trailing JSON", key: event.Key(), payload: wrongDecode, inputQuarantine: "invalid_envelope", appliedReason: "invalid_envelope"},
		{name: "unknown data field", key: event.Key(), payload: unknownPayload, inputQuarantine: "invalid_envelope", appliedReason: "invalid_envelope"},
		{name: "stored identity conflict", key: event.Key(), payload: payload, appliedReason: "identity_conflict"},
		{name: "outside authoritative history", key: event.Key(), payload: payload, appliedReason: "outside_history"},
		{name: "atomic quarantine failed", key: "other", payload: payload, inputQuarantine: "invalid_key", applyErr: retry},
		{name: "atomic projection failed", key: event.Key(), payload: payload, applyErr: retry},
	} {
		t.Run(test.name, func(t *testing.T) {
			record := &kgo.Record{Topic: source.Topic, Partition: 2, Offset: 7, Key: []byte(test.key), Value: test.payload}
			want := eventbus.BrokerRecord{Source: source, Partition: record.Partition, Offset: record.Offset, QuarantineReason: test.inputQuarantine}
			if test.inputQuarantine == "" {
				want.Event = event
			}
			writes := 0
			projector := testProjector{
				apply: func(received eventbus.BrokerRecord) (string, error) {
					writes++
					if received != want {
						t.Fatalf("atomic broker record %+v, want %+v", received, want)
					}
					return test.appliedReason, test.applyErr
				},
			}
			if err := projectRecord(t.Context(), projector, source, record); !errors.Is(err, test.applyErr) {
				t.Fatalf("project record returned %v, want %v", err, test.applyErr)
			}
			if writes != 1 {
				t.Fatalf("record was passed to the atomic Store boundary %d times", writes)
			}
		})
	}
}

type testProjector struct {
	apply func(eventbus.BrokerRecord) (string, error)
}

func (testProjector) CheckBrokerOffsets(context.Context, eventbus.BrokerSource, map[int32]int64) error {
	return errors.New("single-record projection unexpectedly checked the broker offsets")
}

func (projector testProjector) ApplyBrokerRecord(_ context.Context, record eventbus.BrokerRecord) (string, error) {
	return projector.apply(record)
}
