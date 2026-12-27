package eventbus

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func receivedRecord(t *testing.T, m Message) ReceivedMessage {
	t.Helper()
	record, err := m.Record()
	if err != nil {
		t.Fatal(err)
	}
	r := ReceivedMessage{Key: []byte(record.Key), Value: record.Payload}
	r.Source.Topic = m.Destination
	for k, v := range record.Headers {
		r.Headers = append(r.Headers, RawHeader{k, []byte(v)})
	}
	return r
}

func TestReceivedMessageDigests(t *testing.T) {
	m := testMessage()
	record, err := m.Record()
	if err != nil {
		t.Fatal(err)
	}
	r := receivedRecord(t, m)
	r.Headers = append(r.Headers, RawHeader{"traceparent", []byte("attempt")})
	_, original := r.Raw()
	slices.Reverse(r.Headers)
	_, changed := r.Raw()
	_, digest, err := r.Parse()
	if err != nil || digest != record.Digest() || original == changed {
		t.Fatalf("header order: digest=%x err=%v", digest, err)
	}
	r.Headers[0].Value = []byte("retry")
	_, retry := r.Raw()
	_, again, err := r.Parse()
	if err != nil || again != digest || retry == changed {
		t.Fatalf("trace change: digest=%x err=%v", again, err)
	}
	r.Headers = append(r.Headers, RawHeader{"traceparent", nil})
	_, nullHeader := r.Raw()
	r.Headers[len(r.Headers)-1].Value = []byte{}
	_, emptyHeader := r.Raw()
	if nullHeader == emptyHeader {
		t.Fatal("lost null header")
	}
	if _, _, err := r.Parse(); !errors.Is(err, ErrMessageHeaders) {
		t.Fatalf("duplicate trace: %v", err)
	}
}

func TestMessageStreamProgress(t *testing.T) {
	m := testMessage()
	_, key := m.Stream()
	other := m
	other.Source = "urn:aster:planning"
	if _, otherKey := other.Stream(); otherKey == key {
		t.Fatal("domain streams share a key")
	}
	if seq, err := m.ProjectSequence(m.Sequence - 1); err != nil || seq != 0 {
		t.Fatalf("domain receipt = %d, %v", seq, err)
	}
	if _, err := m.ProjectSequence(m.Sequence); !errors.Is(err, ErrMessageSequence) {
		t.Fatalf("reused source sequence = %v", err)
	}
	m.Destination = ProjectStreamTopic
	if seq, err := m.ProjectSequence(1); err != nil || seq != 2 {
		t.Fatalf("project receipt = %d, %v", seq, err)
	}
}

func TestMessageDamage(t *testing.T) {
	m := testMessage()
	major, marker := m, m
	major.Type = "io.aster.workitem.updated.v2"
	marker.Destination = ProjectStreamTopic
	duplicate := receivedRecord(t, m)
	duplicate.Headers = append(duplicate.Headers, duplicate.Headers[0])
	oversized := receivedRecord(t, m)
	oversized.Headers = append(oversized.Headers, RawHeader{"tracestate", make([]byte, MaxMessageBytes)})
	badKey := receivedRecord(t, m)
	badKey.Key = nil
	for _, tc := range []struct {
		r    ReceivedMessage
		want error
	}{
		{duplicate, ErrMessageHeaders}, {oversized, ErrMessagePayload}, {badKey, ErrMessageKey},
		{receivedRecord(t, major), ErrMessageMajor}, {receivedRecord(t, marker), ErrMessageMarker},
	} {
		_, _, err := tc.r.Parse()
		if !errors.Is(err, tc.want) {
			t.Errorf("got %v, want %v", err, tc.want)
		}
	}
	for _, err := range []error{ErrMessageHeaders, ErrMessageMetadata, ErrMessageKey, ErrMessagePayload, ErrMessageIdentity, ErrMessageSequence, ErrMessageMajor, ErrMessageMarker} {
		if reason, definite := MessageFailure(fmt.Errorf("decode: %w", err)); reason != err.Error() || !definite {
			t.Errorf("damage %v: %q %t", err, reason, definite)
		}
	}
	if reason, definite := MessageFailure(ErrMessageHandler); reason == "" || definite {
		t.Fatal("handler error should count towards retry limit")
	}
	for _, err := range []error{errors.New("database unavailable"), ErrMessageOffset, ErrMessagePaused, ErrMessageOriginal} {
		if reason, definite := MessageFailure(err); reason != "" || definite {
			t.Errorf("counted infrastructure or position error %v", err)
		}
	}
}
