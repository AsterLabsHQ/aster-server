package kafkaevents

import (
	"slices"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	env := map[string]string{"ONES_KAFKA_BROKERS": "localhost:9092, broker:9093"}
	getenv := func(key string) string { return env[key] }
	cfg, err := LoadConfig(getenv)
	if err != nil || !slices.Equal(cfg.brokers, []string{"localhost:9092", "broker:9093"}) {
		t.Fatalf("message config: brokers = %v, err = %v", cfg.brokers, err)
	}
	env["ONES_KAFKA_TLS"] = "invalid"
	if _, err := LoadConfig(getenv); err == nil {
		t.Fatal("message config accepted invalid TLS setting")
	}
	delete(env, "ONES_KAFKA_TLS")
	for _, brokers := range []string{"", "broker", "broker:0", "broker:9092,", "user@broker:9092"} {
		env["ONES_KAFKA_BROKERS"] = brokers
		if _, err := LoadConfig(getenv); err == nil {
			t.Errorf("accepted invalid brokers %q", brokers)
		}
	}
}
