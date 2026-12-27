package kafkaevents

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kmsg"

	eventbusbiz "github.com/AsterLabsHQ/aster-server/internal/biz/eventbus"
)

func readConsumerSource(ctx context.Context, client kmsg.Requestor, topic, group string) (eventbusbiz.BrokerSource, error) {
	request := kmsg.NewPtrMetadataRequest()
	request.Topics = []kmsg.MetadataRequestTopic{{Topic: &topic}}
	request.AllowAutoTopicCreation = false
	response, err := request.RequestWith(ctx, client)
	if err != nil {
		return eventbusbiz.BrokerSource{}, brokerRequestError("read Kafka consumer source", err)
	}
	if response.ClusterID == nil || *response.ClusterID == "" || len(response.Topics) != 1 ||
		response.Topics[0].Topic == nil || *response.Topics[0].Topic != topic {
		return eventbusbiz.BrokerSource{}, errors.New("Kafka cluster and topic identity are required for consumption")
	}
	metadata := response.Topics[0]
	if err := kerr.ErrorForCode(metadata.ErrorCode); err != nil {
		return eventbusbiz.BrokerSource{}, fmt.Errorf("read Kafka consumer topic: %w", err)
	}
	topicID := uuid.UUID(metadata.TopicID)
	if topicID == uuid.Nil || len(metadata.Partitions) == 0 {
		return eventbusbiz.BrokerSource{}, errors.New("Kafka consumer topic lacks an ID or partitions")
	}
	return eventbusbiz.BrokerSource{ClusterID: *response.ClusterID, TopicID: topicID.String(), Topic: topic, GroupID: group}, nil
}

// partitionStart reads just the assigned partition's oldest available offset.
func partitionStart(ctx context.Context, client kmsg.Requestor, topic string, id int32) (int64, error) {
	request := kmsg.NewPtrListOffsetsRequest()
	partition := kmsg.NewListOffsetsRequestTopicPartition()
	partition.Partition, partition.Timestamp = id, -2
	request.Topics = []kmsg.ListOffsetsRequestTopic{{Topic: topic, Partitions: []kmsg.ListOffsetsRequestTopicPartition{partition}}}
	response, err := request.RequestWith(ctx, client)
	if err != nil {
		return 0, brokerRequestError("read Kafka partition start", err)
	}
	if len(response.Topics) != 1 || response.Topics[0].Topic != topic || len(response.Topics[0].Partitions) != 1 {
		return 0, errors.New("Kafka response does not match the assigned topic and partition")
	}
	result := response.Topics[0].Partitions[0]
	if err := kerr.ErrorForCode(result.ErrorCode); err != nil {
		return 0, fmt.Errorf("read Kafka start for partition %d: %w", id, err)
	}
	if result.Partition != id || result.Offset < 0 || response.Version == 0 {
		return 0, fmt.Errorf("Kafka returned an invalid start for partition %d", id)
	}
	return result.Offset, nil
}

func brokerRequestError(operation string, err error) error {
	// Error messages supplied by a broker or dialer may contain SASL details.
	// Return only protocol error descriptions and known context errors.
	var brokerError *kerr.Error
	if errors.As(err, &brokerError) {
		return fmt.Errorf("%s: %w", operation, kerr.ErrorForCode(brokerError.Code))
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", operation, context.Canceled)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", operation, context.DeadlineExceeded)
	}
	return fmt.Errorf("%s: Kafka broker request failed", operation)
}
