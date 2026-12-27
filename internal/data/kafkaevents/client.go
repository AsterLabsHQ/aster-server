package kafkaevents

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
)

func openClient(ctx context.Context, topic string, options []kgo.Opt) (*kgo.Client, error) {
	client, err := kgo.NewClient(options...)
	if err != nil {
		return nil, fmt.Errorf("configure Kafka client: %w", err)
	}
	probe, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if topic == "" {
		// Per-record destinations are checked by ProduceSync.
		err = client.Ping(probe)
	} else {
		err = requireTopic(probe, client, topic)
	}
	if err != nil {
		client.Close()
		return nil, err
	}
	return client, nil
}

func requireTopic(ctx context.Context, client *kgo.Client, topic string) error {
	request := kmsg.NewPtrMetadataRequest()
	request.Topics = []kmsg.MetadataRequestTopic{{Topic: &topic}}
	request.AllowAutoTopicCreation = false
	metadata, err := request.RequestWith(ctx, client)
	if err != nil {
		return fmt.Errorf("connect to Kafka topic: %w", err)
	}
	for _, found := range metadata.Topics {
		if found.Topic == nil || *found.Topic != topic {
			continue
		}
		if err := kerr.ErrorForCode(found.ErrorCode); err != nil {
			return fmt.Errorf("read Kafka topic metadata: %w", err)
		}
		if len(found.Partitions) == 0 {
			return errors.New("Kafka topic has no partitions")
		}
		return nil
	}
	return errors.New("Kafka topic metadata is unavailable")
}
