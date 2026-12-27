package kafkaevents

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kmsg"
)

type brokerRequestFunc func(kmsg.Request) (kmsg.Response, error)

func (request brokerRequestFunc) Request(_ context.Context, message kmsg.Request) (kmsg.Response, error) {
	return request(message)
}

func TestBrokerRequestErrorsRedactBrokerText(t *testing.T) {
	for _, err := range []error{fmt.Errorf("sensitive-value: %w", kerr.SaslAuthenticationFailed), errors.New("sensitive-value")} {
		redacted := brokerRequestError("read Kafka", err)
		if strings.Contains(redacted.Error(), "sensitive-value") {
			t.Fatalf("leaked broker data in error: %v", redacted)
		}
	}
	if err := brokerRequestError("read Kafka", context.DeadlineExceeded); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("request lost deadline: %v", err)
	}
}

func TestReadConsumerSource(t *testing.T) {
	consumer, broker, _ := testMessageConsumer()
	for _, mutate := range []func(*kmsg.MetadataResponse){
		nil,
		func(r *kmsg.MetadataResponse) { r.ClusterID = nil },
		func(r *kmsg.MetadataResponse) { r.Topics[0].TopicID = [16]byte{} },
		func(r *kmsg.MetadataResponse) { r.Topics[0].Partitions = nil },
		func(r *kmsg.MetadataResponse) { r.Topics[0].ErrorCode = kerr.TopicAuthorizationFailed.Code },
	} {
		client := brokerRequestFunc(func(message kmsg.Request) (kmsg.Response, error) {
			request := message.(*kmsg.MetadataRequest)
			if request.AllowAutoTopicCreation || len(request.Topics) != 1 || request.Topics[0].Topic == nil || *request.Topics[0].Topic != messageTestTopic {
				t.Fatalf("unexpected metadata request: %+v", request)
			}
			reply, err := broker.Request(t.Context(), message)
			if err == nil && mutate != nil {
				mutate(reply.(*kmsg.MetadataResponse))
			}
			return reply, err
		})
		source, err := readConsumerSource(t.Context(), client, messageTestTopic, consumer.source.GroupID)
		if mutate == nil {
			if err != nil || source != consumer.source {
				t.Fatalf("consumer source = %+v, err = %v", source, err)
			}
		} else if err == nil {
			t.Fatalf("accepted invalid source %+v", source)
		}
	}
}

func TestPartitionStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*kmsg.ListOffsetsResponse)
		want error
	}{
		{"ok", nil, nil},
		{"missing partition", func(reply *kmsg.ListOffsetsResponse) { reply.Topics[0].Partitions = nil }, nil},
		{"duplicate partition", func(reply *kmsg.ListOffsetsResponse) {
			reply.Topics[0].Partitions = append(reply.Topics[0].Partitions, reply.Topics[0].Partitions[0])
		}, nil},
		{"another partition", func(reply *kmsg.ListOffsetsResponse) { reply.Topics[0].Partitions[0].Partition++ }, nil},
		{"negative offset", func(reply *kmsg.ListOffsetsResponse) { reply.Topics[0].Partitions[0].Offset = -1 }, nil},
		{"access denied", func(reply *kmsg.ListOffsetsResponse) {
			reply.Topics[0].Partitions[0].ErrorCode = kerr.TopicAuthorizationFailed.Code
		}, kerr.TopicAuthorizationFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := brokerRequestFunc(func(message kmsg.Request) (kmsg.Response, error) {
				request := message.(*kmsg.ListOffsetsRequest)
				if request.ReplicaID != -1 || request.IsolationLevel != 0 || len(request.Topics) != 1 ||
					request.Topics[0].Topic != messageTestTopic || len(request.Topics[0].Partitions) != 1 {
					t.Fatalf("unexpected partition request: %+v", request)
				}
				if part := request.Topics[0].Partitions[0]; part.Partition != 2 || part.CurrentLeaderEpoch != -1 || part.Timestamp != -2 {
					t.Fatalf("unexpected partition selector: %+v", part)
				}
				reply := &kmsg.ListOffsetsResponse{Version: 8, Topics: []kmsg.ListOffsetsResponseTopic{{
					Topic: messageTestTopic, Partitions: []kmsg.ListOffsetsResponseTopicPartition{{Partition: 2, Offset: 17}},
				}}}
				if tc.edit != nil {
					tc.edit(reply)
				}
				return reply, nil
			})
			start, err := partitionStart(t.Context(), client, messageTestTopic, 2)
			if tc.edit == nil {
				if start != 17 || err != nil {
					t.Fatalf("start = %d, err = %v", start, err)
				}
			} else if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("invalid partition response: %v", err)
			}
		})
	}
}
