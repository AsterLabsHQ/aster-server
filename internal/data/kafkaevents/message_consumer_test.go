package kafkaevents

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

const messageTestTopic = "aster.workitem.v1"

var messageTestTopicID = [16]byte{1, 2, 3}

type messageBroker struct {
	messageClient
	paused    map[int32]bool
	seeks     map[int32]int64
	commits   []*kgo.Record
	commitErr error
}

func (b *messageBroker) Request(_ context.Context, request kmsg.Request) (kmsg.Response, error) {
	switch r := request.(type) {
	case *kmsg.MetadataRequest:
		cluster, topic := "cluster", messageTestTopic
		return &kmsg.MetadataResponse{ClusterID: &cluster, Topics: []kmsg.MetadataResponseTopic{{
			Topic: &topic, TopicID: messageTestTopicID,
			Partitions: []kmsg.MetadataResponseTopicPartition{{Partition: 0}, {Partition: 1}, {Partition: 2}, {Partition: 3}, {Partition: 4}},
		}}}, nil
	case *kmsg.ListOffsetsRequest:
		id := r.Topics[0].Partitions[0].Partition
		start := int64(0)
		if id == 2 {
			start = 18
		}
		return &kmsg.ListOffsetsResponse{Version: 8, Topics: []kmsg.ListOffsetsResponseTopic{{Topic: messageTestTopic, Partitions: []kmsg.ListOffsetsResponseTopicPartition{{Partition: id, Offset: start}}}}}, nil
	}
	panic("unexpected request")
}

func (b *messageBroker) PauseFetchPartitions(parts map[string][]int32) map[string][]int32 {
	for _, id := range parts[messageTestTopic] {
		b.paused[id] = true
	}
	return nil
}
func (b *messageBroker) ResumeFetchPartitions(parts map[string][]int32) {
	for _, id := range parts[messageTestTopic] {
		delete(b.paused, id)
	}
}
func (b *messageBroker) SetOffsets(parts map[string]map[int32]kgo.EpochOffset) {
	for id, offset := range parts[messageTestTopic] {
		b.seeks[id] = offset.Offset
	}
}
func (b *messageBroker) CommitRecords(_ context.Context, records ...*kgo.Record) error {
	if b.commitErr != nil {
		return b.commitErr
	}
	b.commits = append(b.commits, records...)
	return nil
}

type fakeMessageProjector struct {
	origin   trace.SpanContext
	applied  []eventbusbiz.ReceivedMessage
	released []int64
	err      error
	outage   error // of the position store
}

func (p *fakeMessageProjector) Position(_ context.Context, part eventbusbiz.MessagePartition) (eventbusbiz.MessagePosition, error) {
	if p.outage != nil {
		return eventbusbiz.MessagePosition{}, p.outage
	}
	return eventbusbiz.MessagePosition{NextOffset: 17, Paused: part.Partition == 3}, nil
}
func (p *fakeMessageProjector) Process(ctx context.Context, record eventbusbiz.ReceivedMessage, release bool) (bool, error) {
	p.origin = trace.SpanContextFromContext(ctx)
	p.applied = append(p.applied, record)
	if release {
		p.released = append(p.released, record.Offset)
	}
	if record.Partition == 0 && !release {
		return true, eventbusbiz.ErrMessageHeaders
	}
	return false, p.err
}

func testMessageConsumer() (*MessageConsumer, *messageBroker, *fakeMessageProjector) {
	b := &messageBroker{paused: map[int32]bool{}, seeks: map[int32]int64{}}
	p := &fakeMessageProjector{}
	source := eventbusbiz.BrokerSource{ClusterID: "cluster", TopicID: uuid.UUID(messageTestTopicID).String(), Topic: messageTestTopic, GroupID: "message-test-group"}
	return &MessageConsumer{client: b, name: "consumer", source: source, projector: p, pauses: map[int32]partitionPause{}, delays: map[int32]time.Duration{}}, b, p
}

func TestMessageAssignment(t *testing.T) {
	c, b, _ := testMessageConsumer()
	ctx := t.Context()
	offsets := map[string]map[int32]kgo.Offset{messageTestTopic: {1: kgo.NewOffset().At(18), 2: kgo.NewOffset().At(17), 3: kgo.NewOffset().At(16), 4: kgo.NewOffset().AtStart()}}
	got, err := c.assign(ctx, offsets)
	if err != nil || !b.paused[1] || !b.paused[2] || !b.paused[3] || b.paused[4] || got[messageTestTopic][4].EpochOffset().Offset != 17 {
		t.Fatalf("assignment: %v, paused %v, err %v", got, b.paused, err)
	}
	if _, err := c.position(ctx, 1, 18); !errors.Is(err, eventbusbiz.ErrBrokerOffsetAhead) {
		t.Fatalf("ahead: %v", err)
	}
	if _, err := c.position(ctx, 2, 17); !errors.Is(err, eventbusbiz.ErrMessageOffset) {
		t.Fatalf("expired: %v", err)
	}
	if c.RequestRelease(1, 17) == nil || c.RequestRelease(3, 18) == nil || c.RequestRelease(3, 17) != nil {
		t.Fatal("release allowed outside quarantine or wrong offset")
	}
	c.revoke(ctx, nil, map[string][]int32{messageTestTopic: {3}})
	c.resume(time.Now())
	if len(b.seeks) != 0 || c.RequestRelease(3, 17) == nil {
		t.Fatal("release survived a rebalance")
	}
	if _, err := c.assign(ctx, offsets); err != nil || c.RequestRelease(3, 17) != nil {
		t.Fatal("pause not restored on reassignment")
	}
	c.source.ClusterID = "another"
	if _, err := c.assign(ctx, offsets); err != nil || !b.paused[4] {
		t.Fatal("source change allowed")
	}
	c.source.ClusterID = "cluster"
	c.relocate(ctx, time.Now().Add(time.Hour))
	if !b.paused[4] {
		t.Fatal("source change needs a new assignment")
	}
}

func TestMessageAssignmentOutage(t *testing.T) {
	c, b, p := testMessageConsumer()
	ctx := t.Context()
	p.outage = errors.New("database offline")
	offsets := map[string]map[int32]kgo.Offset{messageTestTopic: {1: kgo.NewOffset().At(18), 3: kgo.NewOffset().At(17), 4: kgo.NewOffset().AtStart()}}
	if _, err := c.assign(ctx, offsets); err != nil || len(b.paused) != 3 {
		t.Fatalf("paused %v, err %v", b.paused, err)
	}
	c.relocate(ctx, time.Now())
	if c.delays[4] != time.Second {
		t.Fatalf("checked again before the delay: %v", c.delays)
	}
	c.relocate(ctx, time.Now().Add(time.Minute))
	if len(b.paused) != 3 || c.delays[4] != 2*time.Second {
		t.Fatalf("paused %v, delays %v", b.paused, c.delays)
	}
	p.outage = nil
	c.relocate(ctx, time.Now().Add(time.Minute))
	// Partition 1 is ahead of the database, 3 has a stored pause.
	if !b.paused[1] || !b.paused[3] || b.paused[4] || len(b.seeks) != 1 || b.seeks[4] != 17 {
		t.Fatalf("paused %v, seeks %v", b.paused, b.seeks)
	}
	if c.RequestRelease(3, 17) != nil || c.RequestRelease(1, 17) == nil {
		t.Fatal("the outage changed the reason of a pause")
	}
}

func TestMessagePauseAndRelease(t *testing.T) {
	c, b, p := testMessageConsumer()
	ctx := t.Context()
	bad := &kgo.Record{Topic: messageTestTopic, Partition: 0, Offset: 17, Headers: []kgo.RecordHeader{{Key: "duplicate", Value: nil}, {Key: "duplicate", Value: []byte{}}}}
	later := &kgo.Record{Topic: messageTestTopic, Partition: 0, Offset: 18}
	other := &kgo.Record{Topic: messageTestTopic, Partition: 1, Offset: 17}
	fetches := kgo.Fetches{{Topics: []kgo.FetchTopic{{Topic: messageTestTopic, TopicID: messageTestTopicID, Partitions: []kgo.FetchPartition{
		{Partition: 0, Records: []*kgo.Record{bad, later}},
		{Partition: 1, Records: []*kgo.Record{other}},
	}}}}}
	if err := c.consume(ctx, fetches); err != nil {
		t.Fatal(err)
	}
	if !b.paused[0] || b.paused[1] || !slices.Equal(b.commits, []*kgo.Record{other}) || len(p.applied) != 2 {
		t.Fatalf("paused %v, commits %v, applied %v", b.paused, b.commits, p.applied)
	}
	if !reflect.DeepEqual(p.applied[0].Headers, []eventbusbiz.RawHeader{{Key: "duplicate", Value: nil}, {Key: "duplicate", Value: []byte{}}}) {
		t.Fatal("lost raw headers")
	}
	if err := c.RequestRelease(0, 17); err != nil {
		t.Fatal(err)
	}
	c.resume(time.Now())
	if b.paused[0] || b.seeks[0] != 17 {
		t.Fatal("did not seek original")
	}
	p.err = eventbusbiz.ErrMessageOriginal
	c.process(ctx, bad)
	c.process(ctx, later)
	if !b.paused[0] || len(b.commits) != 1 || len(p.applied) != 3 {
		t.Fatal("failed release advanced the partition")
	}
	p.err = nil
	if err := c.RequestRelease(0, 17); err != nil {
		t.Fatal(err)
	}
	c.resume(time.Now())
	c.process(ctx, bad)
	c.process(ctx, other)
	if !slices.Equal(p.released, []int64{17, 17}) || !slices.Equal(b.commits, []*kgo.Record{other, bad, other}) {
		t.Fatal("release did not commit exactly the original")
	}
}

func TestMessageOutage(t *testing.T) {
	c, b, p := testMessageConsumer()
	r := &kgo.Record{Topic: messageTestTopic, Partition: 1, Offset: 17}
	p.err = errors.New("database offline")
	c.process(t.Context(), r)
	if !b.paused[1] || len(b.commits) > 0 || c.RequestRelease(1, 17) == nil {
		t.Fatal("database outage advanced or quarantined")
	}
	c.resume(time.Now().Add(time.Minute))
	p.err = nil
	b.commitErr = errors.New("broker offline")
	c.process(t.Context(), r)
	if !b.paused[1] || len(b.commits) > 0 || c.RequestRelease(1, 17) == nil {
		t.Fatal("broker outage advanced or quarantined")
	}
	c.resume(time.Now().Add(time.Minute))
	b.commitErr = nil
	c.process(t.Context(), r)
	if b.paused[1] || b.seeks[1] != 17 || len(b.commits) != 1 || len(p.released) > 0 || len(c.delays) > 0 {
		t.Fatal("retry did not recover")
	}
}

func TestMessageConsumerRequiresAssignedTopicID(t *testing.T) {
	for _, id := range [][16]byte{{}, {4, 5, 6}} {
		c, b, p := testMessageConsumer()
		r := &kgo.Record{Topic: messageTestTopic, Partition: 1, Offset: 17}
		fetches := kgo.Fetches{{Topics: []kgo.FetchTopic{{
			Topic: messageTestTopic, TopicID: id,
			Partitions: []kgo.FetchPartition{{Partition: 1, Records: []*kgo.Record{r}}},
		}}}}
		if err := c.consume(t.Context(), fetches); err != nil || !b.paused[1] || len(b.commits) != 0 || len(p.applied) != 0 {
			t.Fatalf("topic %x: err=%v paused=%v commits=%d applied=%d", id, err, b.paused, len(b.commits), len(p.applied))
		}
	}
}

func TestMessageTraceContextPropagation(t *testing.T) {
	previous := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previous) })

	c, b, p := testMessageConsumer()
	ctx := propagation.TraceContext{}.Extract(t.Context(), propagation.MapCarrier{
		"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"tracestate":  "vendor=value",
	})
	r, err := buildMessageRecord(ctx, messageTestTopic, eventbusbiz.Record{Key: "tenant/item/1"})
	if err != nil {
		t.Fatal(err)
	}
	r.Partition, r.Offset = 1, 17
	c.process(t.Context(), r)
	want := trace.SpanContextFromContext(ctx)
	if !p.origin.IsValid() || !p.origin.IsRemote() || p.origin.TraceID() != want.TraceID() ||
		p.origin.SpanID() != want.SpanID() || p.origin.TraceState().Get("vendor") != "value" || len(b.commits) != 1 {
		t.Fatalf("message projector lost its producer context: %+v", p.origin)
	}
}
