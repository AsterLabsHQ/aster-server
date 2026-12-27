package eventbus

import (
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"
)

func testMessage() Message {
	return Message{
		Destination: "aster.workitem.v1", ID: "0190b6a0-0000-7000-8000-000000000001",
		Source: "urn:aster:workitem", Type: "io.aster.workitem.updated.v1",
		DataSchema: "urn:aster:schema:workitem:WorkItemUpdatedV1:1.2.0", Subject: "work_item/item-1",
		TenantID: "tenant", ProjectID: "project", OccurredAt: time.Date(2026, 12, 27, 1, 2, 3, 4000, time.UTC),
		Sequence: 7, Payload: []byte{0, 1, 2},
	}
}

func TestMessageRecordRoundTrip(t *testing.T) {
	domain := testMessage()
	projectCopy := domain
	projectCopy.Destination, projectCopy.OriginID = ProjectStreamTopic, domain.ID
	projectCopy.ID = "0190b6a0-0000-7000-8000-000000000002"
	for key, message := range map[string]Message{"tenant/work_item/item-1": domain, "tenant/project": projectCopy} {
		record, err := message.Record()
		if err != nil {
			t.Fatal(err)
		}
		if record.Key != key || record.Headers["ce_time"] != "2026-12-27T01:02:03.000004Z" || record.Headers["ce_sequence"] != "7" {
			t.Fatalf("record = %+v", record)
		}
		if _, ok := record.Headers["ce_spaceid"]; ok {
			t.Fatal("an absent attribute was written")
		}
		parsed, err := ParseRecord(message.Destination, record)
		if err != nil || !reflect.DeepEqual(parsed, message) {
			t.Fatalf("parsed = %+v, %v", parsed, err)
		}
	}
}

func TestMessageRejectsInvalidContent(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*Message)
		want   error
	}{
		"type of another domain":    {func(m *Message) { m.Type = "io.aster.project.updated.v1" }, ErrMessageMetadata},
		"schema of another domain":  {func(m *Message) { m.DataSchema = "urn:aster:schema:project:UpdatedV1:1.0.0" }, ErrMessageMetadata},
		"topic of another domain":   {func(m *Message) { m.Destination = "aster.project.v1" }, ErrMessageMetadata},
		"type without version":      {func(m *Message) { m.Type = "io.aster.workitem.updated" }, ErrMessageMetadata},
		"upper case identity":       {func(m *Message) { m.ID = strings.ToUpper("0190b6a0-0000-7000-8000-00000000000a") }, ErrMessageMetadata},
		"copy on a domain topic":    {func(m *Message) { m.OriginID = m.ID }, ErrMessageMetadata},
		"time below a microsecond":  {func(m *Message) { m.OccurredAt = m.OccurredAt.Add(1) }, ErrMessageMetadata},
		"no time":                   {func(m *Message) { m.OccurredAt = time.Time{} }, ErrMessageMetadata},
		"negative sequence":         {func(m *Message) { m.Sequence = -1 }, ErrMessageMetadata},
		"subject without aggregate": {func(m *Message) { m.Subject = "item-1" }, ErrMessageKey},
		"subject with three parts":  {func(m *Message) { m.Subject = "work_item/a/b" }, ErrMessageKey},
		"tenant with a separator":   {func(m *Message) { m.TenantID = "a/b" }, ErrMessageKey},
		"project stream, no project": {func(m *Message) {
			m.Destination, m.ProjectID = ProjectStreamTopic, ""
		}, ErrMessageKey},
	} {
		t.Run(name, func(t *testing.T) {
			message := testMessage()
			test.change(&message)
			if err := message.ValidateContent(); !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}
	message := testMessage()
	message.Sequence = 0
	if err := message.ValidateContent(); err != nil {
		t.Fatalf("content before its sequence: %v", err)
	}
	if _, err := message.Record(); !errors.Is(err, ErrMessageMetadata) {
		t.Fatalf("record without a sequence: %v", err)
	}
}

func TestParseRecordRejectsAlteredRecords(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*Record)
		want   error
	}{
		"other key":          {func(r *Record) { r.Key = "tenant/work_item/item-2" }, ErrMessageKey},
		"unknown header":     {func(r *Record) { r.Headers["ce_other"] = "1" }, ErrMessageHeaders},
		"empty attribute":    {func(r *Record) { r.Headers["ce_spaceid"] = "" }, ErrMessageHeaders},
		"other content type": {func(r *Record) { r.Headers["content-type"] = "application/json" }, ErrMessageHeaders},
		"no version":         {func(r *Record) { delete(r.Headers, "ce_specversion") }, ErrMessageHeaders},
		"padded sequence":    {func(r *Record) { r.Headers["ce_sequence"] = "07" }, ErrMessageHeaders},
		"time zone":          {func(r *Record) { r.Headers["ce_time"] = "2026-12-27T01:02:03+08:00" }, ErrMessageHeaders},
		"no identity":        {func(r *Record) { delete(r.Headers, "ce_id") }, ErrMessageMetadata},
		"too large":          {func(r *Record) { r.Payload = make([]byte, MaxMessageBytes) }, ErrMessagePayload},
	} {
		t.Run(name, func(t *testing.T) {
			record, err := testMessage().Record()
			if err != nil {
				t.Fatal(err)
			}
			test.change(&record)
			if _, err := ParseRecord("aster.workitem.v1", record); !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestRecordDigest(t *testing.T) {
	record, err := testMessage().Record()
	if err != nil {
		t.Fatal(err)
	}
	digest := record.Digest()
	same := Record{Key: record.Key, Headers: maps.Clone(record.Headers), Payload: append([]byte(nil), record.Payload...)}
	if same.Digest() != digest {
		t.Fatal("equal records have different digests")
	}
	same.Headers["ce_sequence"] = "8"
	if same.Digest() == digest {
		t.Fatal("the digest ignores a header")
	}
	left := Record{Key: "ab", Payload: []byte("c")}
	right := Record{Key: "a", Payload: []byte("bc")}
	if left.Digest() == right.Digest() {
		t.Fatal("the digest ignores the limits between the parts")
	}
}
