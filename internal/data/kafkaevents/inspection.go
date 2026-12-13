package kafkaevents

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

const inspectionTimeout = 20 * time.Second

type Inspection struct {
	Topic         string                `json:"topic"`
	ConsumerGroup string                `json:"consumerGroup"`
	SampledAt     time.Time             `json:"sampledAt"`
	TopicConfig   InspectionTopicConfig `json:"topicConfig"`
	Partitions    []InspectionPartition `json:"partitions"`
}

type InspectionTopicConfig struct {
	CleanupPolicy  string `json:"cleanupPolicy"`
	RetentionMs    int64  `json:"retentionMs"`
	RetentionBytes int64  `json:"retentionBytes"`
}

type InspectionPartition struct {
	Partition       int32  `json:"partition"`
	EarliestOffset  int64  `json:"earliestOffset"`
	EndOffset       int64  `json:"endOffset"`
	CommittedOffset *int64 `json:"committedOffset"`
	Lag             *int64 `json:"lag"`
	Status          string `json:"status"`
}

// Inspect samples the configured topic and group without joining the group or reading records.
func Inspect(ctx context.Context, config Config) (Inspection, error) {
	if len(config.brokers) == 0 || config.topic == "" || config.group == "" {
		return Inspection{}, errors.New("Kafka inspection requires a configured topic and consumer group")
	}
	options := append(config.clientOptions("ones-event-inspection"), kgo.DisableClientMetrics())
	client, err := kgo.NewClient(options...)
	if err != nil {
		return Inspection{}, inspectionRequestError("configure Kafka inspection client", err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(ctx, inspectionTimeout)
	defer cancel()
	return inspectKafka(ctx, client, config.topic, config.group)
}

func inspectKafka(ctx context.Context, client kmsg.Requestor, topic, group string) (Inspection, error) {
	topicID, partitions, err := inspectTopicPartitions(ctx, client, topic)
	if err != nil {
		return Inspection{}, err
	}
	topicConfig, err := inspectTopicConfig(ctx, client, topic)
	if err != nil {
		return Inspection{}, err
	}
	// Sample commits before either log position so a newly committed offset is
	// not compared to an end position sampled before the corresponding append.
	committed, err := inspectCommittedOffsets(ctx, client, topic, topicID, group, partitions)
	if err != nil {
		return Inspection{}, err
	}
	earliest, err := inspectListOffsets(ctx, client, topic, partitions, -2)
	if err != nil {
		return Inspection{}, err
	}
	end, err := inspectListOffsets(ctx, client, topic, partitions, -1)
	if err != nil {
		return Inspection{}, err
	}
	result := Inspection{Topic: topic, ConsumerGroup: group, SampledAt: time.Now().UTC(), TopicConfig: topicConfig,
		Partitions: make([]InspectionPartition, 0, len(partitions))}
	for _, id := range partitions {
		if earliest[id] > end[id] {
			return Inspection{}, fmt.Errorf("Kafka partition %d has inconsistent offset bounds", id)
		}
		commit, found := committed[id]
		if !found {
			commit = -1
		}
		result.Partitions = append(result.Partitions, inspectionPartition(id, earliest[id], end[id], commit))
	}
	return result, nil
}

func inspectTopicPartitions(ctx context.Context, client kmsg.Requestor, topic string) ([16]byte, []int32, error) {
	request := kmsg.NewPtrMetadataRequest()
	request.Topics = []kmsg.MetadataRequestTopic{{Topic: &topic}}
	request.AllowAutoTopicCreation = false
	response, err := request.RequestWith(ctx, client)
	if err != nil {
		return [16]byte{}, nil, inspectionRequestError("read Kafka topic metadata", err)
	}
	if len(response.Topics) != 1 || response.Topics[0].Topic == nil || *response.Topics[0].Topic != topic {
		return [16]byte{}, nil, errors.New("Kafka topic metadata response does not match the configured topic")
	}
	metadata := response.Topics[0]
	if err := kerr.ErrorForCode(metadata.ErrorCode); err != nil {
		return [16]byte{}, nil, fmt.Errorf("read Kafka topic metadata: %w", err)
	}
	if len(metadata.Partitions) == 0 {
		return [16]byte{}, nil, errors.New("Kafka topic has no partitions")
	}
	partitions := make([]int32, 0, len(metadata.Partitions))
	for _, partition := range metadata.Partitions {
		if err := kerr.ErrorForCode(partition.ErrorCode); err != nil {
			return [16]byte{}, nil, fmt.Errorf("read Kafka metadata for partition %d: %w", partition.Partition, err)
		}
		partitions = append(partitions, partition.Partition)
	}
	slices.Sort(partitions)
	for i, partition := range partitions {
		if int(partition) != i {
			return [16]byte{}, nil, errors.New("Kafka topic metadata has missing or duplicate partitions")
		}
	}
	return metadata.TopicID, partitions, nil
}

func inspectTopicConfig(ctx context.Context, client kmsg.Requestor, topic string) (InspectionTopicConfig, error) {
	names := []string{"cleanup.policy", "retention.ms", "retention.bytes"}
	request := kmsg.NewPtrDescribeConfigsRequest()
	request.Resources = []kmsg.DescribeConfigsRequestResource{{
		ResourceType: kmsg.ConfigResourceTypeTopic, ResourceName: topic, ConfigNames: names,
	}}
	response, err := request.RequestWith(ctx, client)
	if err != nil {
		return InspectionTopicConfig{}, inspectionRequestError("read Kafka topic configuration", err)
	}
	if len(response.Resources) != 1 || response.Resources[0].ResourceType != kmsg.ConfigResourceTypeTopic || response.Resources[0].ResourceName != topic {
		return InspectionTopicConfig{}, errors.New("Kafka configuration response does not match the configured topic")
	}
	resource := response.Resources[0]
	if err := kerr.ErrorForCode(resource.ErrorCode); err != nil {
		return InspectionTopicConfig{}, fmt.Errorf("read Kafka topic configuration: %w", err)
	}
	values := make(map[string]string, len(names))
	for _, setting := range resource.Configs {
		if !slices.Contains(names, setting.Name) {
			continue
		}
		if _, duplicate := values[setting.Name]; duplicate || setting.Value == nil || setting.IsSensitive {
			return InspectionTopicConfig{}, fmt.Errorf("Kafka topic configuration %s is unavailable or duplicated", setting.Name)
		}
		values[setting.Name] = *setting.Value
	}
	for _, name := range names {
		if _, exists := values[name]; !exists {
			return InspectionTopicConfig{}, fmt.Errorf("Kafka topic configuration %s is missing", name)
		}
	}
	policy, err := inspectionCleanupPolicy(values["cleanup.policy"])
	if err != nil {
		return InspectionTopicConfig{}, err
	}
	retentionMs, err := inspectionRetention(values["retention.ms"], "retention.ms")
	if err != nil {
		return InspectionTopicConfig{}, err
	}
	retentionBytes, err := inspectionRetention(values["retention.bytes"], "retention.bytes")
	if err != nil {
		return InspectionTopicConfig{}, err
	}
	return InspectionTopicConfig{CleanupPolicy: policy, RetentionMs: retentionMs, RetentionBytes: retentionBytes}, nil
}

func inspectionCleanupPolicy(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", nil
	}
	policies := strings.Split(value, ",")
	for index, policy := range policies {
		policies[index] = strings.TrimSpace(policy)
		if (policies[index] != "compact" && policies[index] != "delete") || slices.Contains(policies[:index], policies[index]) {
			return "", errors.New("Kafka cleanup.policy has an invalid value")
		}
	}
	slices.Sort(policies)
	return strings.Join(policies, ","), nil
}

func inspectionRetention(value, setting string) (int64, error) {
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number < -1 {
		return 0, fmt.Errorf("Kafka %s has an invalid value", setting)
	}
	return number, nil
}

func inspectCommittedOffsets(ctx context.Context, client kmsg.Requestor, topic string, topicID [16]byte, group string, partitions []int32) (map[int32]int64, error) {
	request := kmsg.NewPtrOffsetFetchRequest()
	request.RequireStable = true
	entry := kmsg.NewOffsetFetchRequestGroup()
	entry.Group = group
	entry.Topics = []kmsg.OffsetFetchRequestGroupTopic{{Topic: topic, TopicID: topicID, Partitions: partitions}}
	request.Groups = []kmsg.OffsetFetchRequestGroup{entry}
	response, err := request.RequestWith(ctx, client)
	if errors.Is(err, kerr.GroupIDNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, inspectionRequestError("read Kafka group offsets", err)
	}
	// franz-go maps older single-group response versions into Groups as well.
	if len(response.Groups) != 1 || response.Groups[0].Group != group {
		return nil, errors.New("Kafka offset response does not match the configured group")
	}
	groupOffsets := response.Groups[0]
	if groupOffsets.ErrorCode == kerr.GroupIDNotFound.Code {
		return nil, nil
	}
	if err := kerr.ErrorForCode(groupOffsets.ErrorCode); err != nil {
		return nil, fmt.Errorf("read Kafka group offsets: %w", err)
	}
	if len(groupOffsets.Topics) != 1 {
		return nil, errors.New("Kafka group offset response does not match the configured topic")
	}
	offsets := groupOffsets.Topics[0]
	if (response.Version < 10 && offsets.Topic != topic) || (response.Version >= 10 && (topicID == ([16]byte{}) || offsets.TopicID != topicID)) {
		return nil, errors.New("Kafka group offset response does not match the configured topic")
	}
	committed := make(map[int32]int64, len(partitions))
	for _, partition := range offsets.Partitions {
		if err := kerr.ErrorForCode(partition.ErrorCode); err != nil {
			return nil, fmt.Errorf("read Kafka group offset for partition %d: %w", partition.Partition, err)
		}
		if err := addInspectionOffset(committed, partitions, partition.Partition, partition.Offset); err != nil {
			return nil, err
		}
	}
	if len(committed) != len(partitions) {
		return nil, errors.New("Kafka group offset response has missing partitions")
	}
	return committed, nil
}

func inspectListOffsets(ctx context.Context, client kmsg.Requestor, topic string, partitions []int32, timestamp int64) (map[int32]int64, error) {
	request := kmsg.NewPtrListOffsetsRequest()
	target := kmsg.ListOffsetsRequestTopic{Topic: topic, Partitions: make([]kmsg.ListOffsetsRequestTopicPartition, 0, len(partitions))}
	for _, id := range partitions {
		partition := kmsg.NewListOffsetsRequestTopicPartition()
		partition.Partition, partition.Timestamp = id, timestamp
		target.Partitions = append(target.Partitions, partition)
	}
	request.Topics = []kmsg.ListOffsetsRequestTopic{target}
	response, err := request.RequestWith(ctx, client)
	if err != nil {
		return nil, inspectionRequestError("read Kafka partition bounds", err)
	}
	if len(response.Topics) != 1 || response.Topics[0].Topic != topic {
		return nil, errors.New("Kafka partition bounds response does not match the configured topic")
	}
	bounds := make(map[int32]int64, len(partitions))
	for _, partition := range response.Topics[0].Partitions {
		if err := kerr.ErrorForCode(partition.ErrorCode); err != nil {
			return nil, fmt.Errorf("read Kafka bounds for partition %d: %w", partition.Partition, err)
		}
		offset := partition.Offset
		if response.Version == 0 {
			if len(partition.OldStyleOffsets) != 1 {
				return nil, fmt.Errorf("Kafka returned an invalid offset bound for partition %d", partition.Partition)
			}
			offset = partition.OldStyleOffsets[0]
		}
		if offset < 0 {
			return nil, fmt.Errorf("Kafka returned an invalid offset bound for partition %d", partition.Partition)
		}
		if err := addInspectionOffset(bounds, partitions, partition.Partition, offset); err != nil {
			return nil, err
		}
	}
	if len(bounds) != len(partitions) {
		return nil, errors.New("Kafka partition bounds response has missing partitions")
	}
	return bounds, nil
}

func addInspectionOffset(offsets map[int32]int64, partitions []int32, id int32, offset int64) error {
	if _, exists := slices.BinarySearch(partitions, id); !exists {
		return fmt.Errorf("Kafka offset response has unexpected partition %d", id)
	}
	if _, duplicate := offsets[id]; duplicate {
		return fmt.Errorf("Kafka offset response has duplicate partition %d", id)
	}
	offsets[id] = offset
	return nil
}

func inspectionPartition(id int32, earliest, end, committed int64) InspectionPartition {
	result := InspectionPartition{Partition: id, EarliestOffset: earliest, EndOffset: end, Status: "uncommitted"}
	if committed == -1 {
		return result
	}
	result.CommittedOffset = &committed
	if committed < earliest || committed > end {
		result.Status = "offset_out_of_range"
		return result
	}
	lag := end - committed
	result.Lag, result.Status = &lag, "caught_up"
	if lag > 0 {
		result.Status = "lagging"
	}
	return result
}

func inspectionRequestError(operation string, err error) error {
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
