package kafkaevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kmsg"
)

type inspectionRequestFunc func(kmsg.Request) (kmsg.Response, error)

func (request inspectionRequestFunc) Request(_ context.Context, message kmsg.Request) (kmsg.Response, error) {
	return request(message)
}

const inspectionTestTopic = "ones-diagnostics"

const inspectionTestGroup = "ones-diagnostics-projector"

var inspectionTestTopicID = [16]byte{1, 2, 3}

func TestInspectKafkaUsesScopedReadOnlyRequests(t *testing.T) {
	var requests []int16
	client := inspectionRequestFunc(func(message kmsg.Request) (kmsg.Response, error) {
		requests = append(requests, message.Key())
		switch request := message.(type) {
		case *kmsg.MetadataRequest:
			if request.AllowAutoTopicCreation || len(request.Topics) != 1 || request.Topics[0].Topic == nil || *request.Topics[0].Topic != inspectionTestTopic {
				t.Fatalf("unexpected metadata request: %+v", request)
			}
		case *kmsg.DescribeConfigsRequest:
			if len(request.Resources) != 1 || request.Resources[0].ResourceType != kmsg.ConfigResourceTypeTopic ||
				request.Resources[0].ResourceName != inspectionTestTopic || request.IncludeSynonyms ||
				!slices.Equal(request.Resources[0].ConfigNames, []string{"cleanup.policy", "retention.ms", "retention.bytes"}) {
				t.Fatalf("unexpected topic configuration request: %+v", request)
			}
		case *kmsg.OffsetFetchRequest:
			if !request.RequireStable || len(request.Groups) != 1 || request.Groups[0].Group != inspectionTestGroup || request.Groups[0].MemberID != nil ||
				len(request.Groups[0].Topics) != 1 || request.Groups[0].Topics[0].Topic != inspectionTestTopic ||
				request.Groups[0].Topics[0].TopicID != inspectionTestTopicID || !slices.Equal(request.Groups[0].Topics[0].Partitions, []int32{0, 1, 2, 3, 4}) {
				t.Fatalf("unexpected group offset fetch: %+v", request)
			}
		case *kmsg.ListOffsetsRequest:
			if request.ReplicaID != -1 || request.IsolationLevel != 0 || len(request.Topics) != 1 ||
				request.Topics[0].Topic != inspectionTestTopic || len(request.Topics[0].Partitions) != 5 {
				t.Fatalf("unexpected partition bounds request: %+v", request)
			}
			timestamp := int64(-2)
			if len(requests) == 5 {
				timestamp = -1
			}
			for index, partition := range request.Topics[0].Partitions {
				if partition.Partition != int32(index) || partition.CurrentLeaderEpoch != -1 || partition.Timestamp != timestamp {
					t.Fatalf("unexpected partition bound selector: %+v", partition)
				}
			}
		default:
			t.Fatalf("unexpected protocol request: %T", request)
		}
		return inspectionTestResponse(message), nil
	})
	before := time.Now()
	result, err := inspectKafka(t.Context(), client, inspectionTestTopic, inspectionTestGroup)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(requests, []int16{3, 32, 9, 2, 2}) {
		t.Fatalf("wrong request order: %v", requests)
	}
	if result.Topic != inspectionTestTopic || result.ConsumerGroup != inspectionTestGroup || result.SampledAt.Before(before) ||
		result.SampledAt.Location() != time.UTC || result.TopicConfig != (InspectionTopicConfig{CleanupPolicy: "compact,delete", RetentionMs: 900000, RetentionBytes: -1}) {
		t.Fatalf("unexpected inspection metadata: %+v", result)
	}
	want := []InspectionPartition{
		{Partition: 0, EarliestOffset: 0, EndOffset: 4, Status: "uncommitted"},
		{Partition: 1, EarliestOffset: 0, EndOffset: 0, CommittedOffset: offsetPointer(0), Lag: offsetPointer(0), Status: "caught_up"},
		{Partition: 2, EarliestOffset: 17, EndOffset: 35, CommittedOffset: offsetPointer(17), Lag: offsetPointer(18), Status: "lagging"},
		{Partition: 3, EarliestOffset: 10, EndOffset: 20, CommittedOffset: offsetPointer(9), Status: "offset_out_of_range"},
		{Partition: 4, EarliestOffset: 10, EndOffset: 20, CommittedOffset: offsetPointer(21), Status: "offset_out_of_range"},
	}
	if !reflect.DeepEqual(result.Partitions, want) {
		t.Fatalf("unexpected partition inspection: %+v", result.Partitions)
	}
	encoded, err := json.Marshal(result)
	if err != nil || !strings.Contains(string(encoded), `"committedOffset":null,"lag":null`) || strings.Contains(string(encoded), "sensitive-value") {
		t.Fatalf("unexpected serialized inspection: %s, %v", encoded, err)
	}
}

func TestInspectKafkaRejectsIncompleteAndUnauthorizedSamples(t *testing.T) {
	for _, trial := range []struct {
		name string
		edit func(kmsg.Response)
		want string
	}{
		{"missing commit row", func(response kmsg.Response) {
			if reply, ok := response.(*kmsg.OffsetFetchResponse); ok {
				reply.Groups[0].Topics[0].Partitions = reply.Groups[0].Topics[0].Partitions[:4]
			}
		}, "missing partitions"},
		{"duplicate bounds row", func(response kmsg.Response) {
			if reply, ok := response.(*kmsg.ListOffsetsResponse); ok {
				reply.Topics[0].Partitions[0].Partition = reply.Topics[0].Partitions[1].Partition
			}
		}, "duplicate partition"},
		{"metadata error", func(response kmsg.Response) {
			if reply, ok := response.(*kmsg.MetadataResponse); ok {
				reply.Topics[0].Partitions[0].ErrorCode = kerr.LeaderNotAvailable.Code
			}
		}, "LEADER_NOT_AVAILABLE"},
		{"config permission error", func(response kmsg.Response) {
			if reply, ok := response.(*kmsg.DescribeConfigsResponse); ok {
				reply.Resources[0].ErrorCode = kerr.TopicAuthorizationFailed.Code
			}
		}, "TOPIC_AUTHORIZATION_FAILED"},
		{"group permission error", func(response kmsg.Response) {
			if reply, ok := response.(*kmsg.OffsetFetchResponse); ok {
				reply.Groups[0].ErrorCode = kerr.GroupAuthorizationFailed.Code
			}
		}, "GROUP_AUTHORIZATION_FAILED"},
		{"partition permission error", func(response kmsg.Response) {
			if reply, ok := response.(*kmsg.OffsetFetchResponse); ok {
				reply.Groups[0].Topics[0].Partitions[0].ErrorCode = kerr.TopicAuthorizationFailed.Code
			}
		}, "TOPIC_AUTHORIZATION_FAILED"},
		{"unexpected topic id", func(response kmsg.Response) {
			if reply, ok := response.(*kmsg.OffsetFetchResponse); ok {
				reply.Groups[0].Topics[0].TopicID = [16]byte{9}
			}
		}, "does not match the configured topic"},
		{"invalid effective retention", func(response kmsg.Response) {
			if reply, ok := response.(*kmsg.DescribeConfigsResponse); ok {
				reply.Resources[0].Configs[1].Value = inspectionStringPointer("sensitive-value")
			}
		}, "retention.ms has an invalid value"},
	} {
		t.Run(trial.name, func(t *testing.T) {
			client := inspectionRequestFunc(func(request kmsg.Request) (kmsg.Response, error) {
				response := inspectionTestResponse(request)
				trial.edit(response)
				return response, nil
			})
			result, err := inspectKafka(t.Context(), client, inspectionTestTopic, inspectionTestGroup)
			if err == nil || !strings.Contains(err.Error(), trial.want) || strings.Contains(err.Error(), "sensitive-value") || result.Topic != "" {
				t.Fatalf("unexpected inspection result %+v, error %v", result, err)
			}
		})
	}
}

func TestInspectKafkaAllowsAnUninitializedGroup(t *testing.T) {
	for _, groupAbsent := range []bool{false, true} {
		client := inspectionRequestFunc(func(request kmsg.Request) (kmsg.Response, error) {
			response := inspectionTestResponse(request)
			if reply, ok := response.(*kmsg.OffsetFetchResponse); ok {
				if groupAbsent {
					return nil, kerr.GroupIDNotFound
				}
				// Explicit partition fetch for a new group can also return
				// a successful -1 response for every requested partition.
				for index := range reply.Groups[0].Topics[0].Partitions {
					reply.Groups[0].Topics[0].Partitions[index].Offset = -1
				}
			}
			return response, nil
		})
		result, err := inspectKafka(t.Context(), client, inspectionTestTopic, inspectionTestGroup)
		if err != nil || len(result.Partitions) != 5 {
			t.Fatalf("inspect uninitialized group: %+v, %v", result, err)
		}
		for _, partition := range result.Partitions {
			if partition.Status != "uncommitted" || partition.CommittedOffset != nil || partition.Lag != nil {
				t.Fatalf("unknown group offsets were treated as committed: %+v", partition)
			}
		}
	}
}

func TestInspectionRequestErrorsRedactBrokerText(t *testing.T) {
	for _, err := range []error{fmt.Errorf("sensitive-value: %w", kerr.SaslAuthenticationFailed), errors.New("sensitive-value")} {
		redacted := inspectionRequestError("read Kafka", err)
		if strings.Contains(redacted.Error(), "sensitive-value") {
			t.Fatalf("leaked broker data in error: %v", redacted)
		}
	}
	if err := inspectionRequestError("read Kafka", context.DeadlineExceeded); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("request lost deadline: %v", err)
	}
}

func inspectionTestResponse(message kmsg.Request) kmsg.Response {
	switch request := message.(type) {
	case *kmsg.MetadataRequest:
		return &kmsg.MetadataResponse{Topics: []kmsg.MetadataResponseTopic{{
			Topic: inspectionStringPointer(inspectionTestTopic), TopicID: inspectionTestTopicID,
			Partitions: []kmsg.MetadataResponseTopicPartition{{Partition: 1}, {Partition: 4}, {Partition: 3}, {Partition: 2}, {Partition: 0}},
		}}}
	case *kmsg.DescribeConfigsRequest:
		return &kmsg.DescribeConfigsResponse{Resources: []kmsg.DescribeConfigsResponseResource{{
			ResourceType: kmsg.ConfigResourceTypeTopic, ResourceName: inspectionTestTopic,
			Configs: []kmsg.DescribeConfigsResponseResourceConfig{
				{Name: "cleanup.policy", Value: inspectionStringPointer("delete, compact")}, {Name: "retention.ms", Value: inspectionStringPointer("900000")},
				{Name: "retention.bytes", Value: inspectionStringPointer("-1")}, {Name: "other.config", Value: inspectionStringPointer("sensitive-value")},
			},
		}}}
	case *kmsg.OffsetFetchRequest:
		return &kmsg.OffsetFetchResponse{Version: 10, Groups: []kmsg.OffsetFetchResponseGroup{{
			Group: inspectionTestGroup, Topics: []kmsg.OffsetFetchResponseGroupTopic{{TopicID: inspectionTestTopicID,
				Partitions: []kmsg.OffsetFetchResponseGroupTopicPartition{{Partition: 2, Offset: 17}, {Partition: 4, Offset: 21},
					{Partition: 1, Offset: 0}, {Partition: 3, Offset: 9}, {Partition: 0, Offset: -1, Metadata: inspectionStringPointer("sensitive-value")}},
			}},
		}}}
	case *kmsg.ListOffsetsRequest:
		offsets := []int64{0, 0, 17, 10, 10}
		if request.Topics[0].Partitions[0].Timestamp == -1 {
			offsets = []int64{4, 0, 35, 20, 20}
		}
		partitions := make([]kmsg.ListOffsetsResponseTopicPartition, 0, len(offsets))
		for index := len(offsets) - 1; index >= 0; index-- {
			partitions = append(partitions, kmsg.ListOffsetsResponseTopicPartition{Partition: int32(index), Offset: offsets[index]})
		}
		return &kmsg.ListOffsetsResponse{Version: 8, Topics: []kmsg.ListOffsetsResponseTopic{{Topic: inspectionTestTopic, Partitions: partitions}}}
	}
	panic("unexpected inspection Kafka request")
}

func offsetPointer(offset int64) *int64 {
	return &offset
}

func inspectionStringPointer(value string) *string {
	return &value
}
