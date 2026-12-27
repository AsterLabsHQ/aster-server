package kafkaevents

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/twmb/franz-go/pkg/sasl/scram"
)

type Config struct {
	brokers []string
	tls     *tlsFiles
	sasl    sasl.Mechanism
}

func LoadConfig(getenv func(string) string) (Config, error) {
	var config Config
	for _, raw := range strings.Split(getenv("ONES_KAFKA_BROKERS"), ",") {
		address := strings.TrimSpace(raw)
		host, port, err := net.SplitHostPort(address)
		portNumber, portErr := strconv.ParseUint(port, 10, 16)
		if err != nil || host == "" || strings.ContainsAny(host, "/@ \t\r\n") || portErr != nil || portNumber == 0 {
			return Config{}, errors.New("ONES_KAFKA_BROKERS must contain comma-separated host:port addresses")
		}
		config.brokers = append(config.brokers, address)
	}
	files, err := loadTLS(getenv)
	if err != nil {
		return Config{}, err
	}
	config.tls = files
	mechanism, err := loadSASL(getenv)
	if err != nil {
		return Config{}, err
	}
	config.sasl = mechanism
	return config, nil
}

func loadSASL(getenv func(string) string) (sasl.Mechanism, error) {
	auth := scram.Auth{User: getenv("ONES_KAFKA_SASL_USERNAME"), Pass: getenv("ONES_KAFKA_SASL_PASSWORD")}
	mechanism := strings.TrimSpace(getenv("ONES_KAFKA_SASL_MECHANISM"))
	if mechanism == "" && auth.User == "" && auth.Pass == "" {
		return nil, nil
	}
	if auth.User == "" || auth.Pass == "" {
		return nil, errors.New("Kafka SASL requires ONES_KAFKA_SASL_USERNAME and ONES_KAFKA_SASL_PASSWORD")
	}
	switch mechanism {
	case "SCRAM-SHA-256":
		return auth.AsSha256Mechanism(), nil
	case "SCRAM-SHA-512":
		return auth.AsSha512Mechanism(), nil
	default:
		return nil, errors.New("ONES_KAFKA_SASL_MECHANISM must be SCRAM-SHA-256 or SCRAM-SHA-512 when credentials are configured")
	}
}

func (config Config) clientOptions(clientID string) []kgo.Opt {
	options := []kgo.Opt{kgo.SeedBrokers(config.brokers...), kgo.ClientID(clientID),
		kgo.DialTimeout(dialTimeout), kgo.RequestTimeoutOverhead(5 * time.Second)}
	if config.tls != nil {
		options = append(options, kgo.Dialer(config.tls.dial))
	}
	if config.sasl != nil {
		options = append(options, kgo.SASL(config.sasl))
	}
	return options
}
