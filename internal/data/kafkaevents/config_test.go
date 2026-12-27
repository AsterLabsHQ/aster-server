package kafkaevents

import "testing"

func TestLoadMessageConfigIgnoresFixedTopic(t *testing.T) {
	env := map[string]string{"ONES_KAFKA_BROKERS": "localhost:9092"}
	getenv := func(key string) string { return env[key] }
	for _, topic := range []string{"", "invalid/name", "fixed-topic"} {
		env["ONES_KAFKA_TOPIC"] = topic
		cfg, err := LoadMessageConfig(getenv)
		if err != nil || cfg.Topic() != "" || len(cfg.brokers) != 1 || cfg.brokers[0] != env["ONES_KAFKA_BROKERS"] {
			t.Fatalf("message config for topic %q: topic = %q, brokers = %v, err = %v", topic, cfg.Topic(), cfg.brokers, err)
		}
		legacy, err := LoadConfig(getenv)
		if topic == "fixed-topic" {
			if err != nil || legacy.Topic() != topic || legacy.group != defaultProjectionGroup {
				t.Fatalf("legacy config: topic = %q, group = %q, err = %v", legacy.Topic(), legacy.group, err)
			}
		} else if err == nil {
			t.Fatalf("legacy config accepted topic %q", topic)
		}
	}
	env["ONES_KAFKA_TLS"] = "invalid"
	if _, err := LoadMessageConfig(getenv); err == nil {
		t.Fatal("message config accepted invalid TLS setting")
	}
}
