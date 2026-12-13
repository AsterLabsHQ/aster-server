package kafkaevents

import (
	"context"
	"strings"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel"
)

const kafkaInstrumentationScope = "github.com/AsterLabsHQ/aster-server/internal/kafkaevents"

// kgoHeaderCarrier adapts Kafka record headers to OTel's TextMapCarrier
// without altering record keys or JSON payloads.
type kgoHeaderCarrier struct {
	headers *[]kgo.RecordHeader
}

func (c kgoHeaderCarrier) Get(key string) string {
	if c.headers == nil {
		return ""
	}
	for _, header := range *c.headers {
		if strings.EqualFold(header.Key, key) {
			return string(header.Value)
		}
	}
	return ""
}

func (c kgoHeaderCarrier) Set(key, value string) {
	if c.headers == nil {
		return
	}
	for i := range *c.headers {
		if strings.EqualFold((*c.headers)[i].Key, key) {
			(*c.headers)[i].Value = []byte(value)
			return
		}
	}
	*c.headers = append(*c.headers, kgo.RecordHeader{Key: key, Value: []byte(value)})
}

func (c kgoHeaderCarrier) Keys() []string {
	if c.headers == nil {
		return nil
	}
	keys := make([]string, 0, len(*c.headers))
	for _, header := range *c.headers {
		keys = append(keys, header.Key)
	}
	return keys
}

func injectRecordTraceContext(ctx context.Context, record *kgo.Record) {
	if record == nil {
		return
	}
	otel.GetTextMapPropagator().Inject(ctx, kgoHeaderCarrier{headers: &record.Headers})
}

func extractRecordTraceContext(ctx context.Context, record *kgo.Record) context.Context {
	if record == nil || len(record.Headers) == 0 {
		return ctx
	}
	return otel.GetTextMapPropagator().Extract(ctx, kgoHeaderCarrier{headers: &record.Headers})
}
