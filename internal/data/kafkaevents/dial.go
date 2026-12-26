package kafkaevents

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"os"
	"strings"
	"time"
)

const dialTimeout = 5 * time.Second

// tlsFiles names the PEM files of broker connections. The broker and the
// client certificate may come from different authorities, so the CA only
// verifies the broker.
type tlsFiles struct {
	ca, cert, key string
}

func loadTLS(getenv func(string) string) (*tlsFiles, error) {
	files := tlsFiles{ca: getenv("ONES_KAFKA_CA"), cert: getenv("ONES_KAFKA_CERT"), key: getenv("ONES_KAFKA_KEY")}
	switch strings.TrimSpace(getenv("ONES_KAFKA_TLS")) {
	case "1":
	case "", "0":
		if files != (tlsFiles{}) {
			return nil, errors.New("ONES_KAFKA_CA, ONES_KAFKA_CERT and ONES_KAFKA_KEY require ONES_KAFKA_TLS=1")
		}
		return nil, nil
	default:
		return nil, errors.New("ONES_KAFKA_TLS must be 0 or 1")
	}
	if (files.cert == "") != (files.key == "") {
		return nil, errors.New("ONES_KAFKA_CERT and ONES_KAFKA_KEY must be set together")
	}
	if _, err := files.config(); err != nil {
		return nil, err
	}
	return &files, nil
}

// config returns only static errors, because LoadConfig shows them to the operator.
func (files tlsFiles) config() (*tls.Config, error) {
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if files.ca != "" {
		roots, err := os.ReadFile(files.ca)
		if err != nil {
			return nil, errors.New("ONES_KAFKA_CA must be a readable file")
		}
		config.RootCAs = x509.NewCertPool()
		if !config.RootCAs.AppendCertsFromPEM(roots) {
			return nil, errors.New("ONES_KAFKA_CA contains no PEM certificate")
		}
	}
	if files.cert != "" {
		pair, err := tls.LoadX509KeyPair(files.cert, files.key)
		if err != nil {
			return nil, errors.New("ONES_KAFKA_CERT and ONES_KAFKA_KEY must be a readable PEM certificate and its key")
		}
		config.Certificates = []tls.Certificate{pair}
	}
	return config, nil
}

// dial reads the files again for each connection, so a renewed certificate
// applies to the next one without a restart. The client retries a dial that
// fell between the replacement of the certificate and its key.
func (files tlsFiles) dial(ctx context.Context, network, address string) (net.Conn, error) {
	config, err := files.config()
	if err != nil {
		return nil, err
	}
	dialer := tls.Dialer{NetDialer: &net.Dialer{Timeout: dialTimeout}, Config: config}
	return dialer.DialContext(ctx, network, address)
}
