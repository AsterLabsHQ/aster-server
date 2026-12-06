package config

import (
	"log/slog"
	"net/url"
	"slices"
	"strings"
)

const redactedMarker = "[REDACTED]"

// SecretString wraps a sensitive string value so formatting, JSON/text
// marshaling, and structured logging never disclose the underlying secret.
type SecretString struct {
	value string
}

// NewSecretString wraps value in a redacted secret container.
func NewSecretString(value string) SecretString {
	return SecretString{value: value}
}

// Value returns the raw secret string for explicit consumption at boundaries.
func (s SecretString) Value() string {
	return s.value
}

// IsEmpty reports whether no secret value is configured.
func (s SecretString) IsEmpty() bool {
	return s.value == ""
}

// String returns a static redaction marker when non-empty.
func (s SecretString) String() string {
	if s.value == "" {
		return ""
	}
	return redactedMarker
}

// GoString prevents %#v formatting from disclosing the secret.
func (s SecretString) GoString() string {
	if s.value == "" {
		return `config.SecretString{}`
	}
	return `config.SecretString{"` + redactedMarker + `"}`
}

// MarshalText masks the secret during text/JSON encoding.
func (s SecretString) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

// LogValue ensures log/slog always logs the redaction marker.
func (s SecretString) LogValue() slog.Value {
	return slog.StringValue(s.String())
}

// SecretBytes wraps sensitive key material so formatting and logging never
// expose raw bytes.
type SecretBytes struct {
	value []byte
}

// NewSecretBytes clones value into a redacted byte container.
func NewSecretBytes(value []byte) SecretBytes {
	return SecretBytes{value: slices.Clone(value)}
}

// Bytes returns a defensive clone of the raw key bytes.
func (s SecretBytes) Bytes() []byte {
	return slices.Clone(s.value)
}

// Len returns the raw secret byte length.
func (s SecretBytes) Len() int {
	return len(s.value)
}

// IsEmpty reports whether no key bytes are configured.
func (s SecretBytes) IsEmpty() bool {
	return len(s.value) == 0
}

// String returns a static redaction marker when non-empty.
func (s SecretBytes) String() string {
	if len(s.value) == 0 {
		return ""
	}
	return redactedMarker
}

// GoString prevents %#v formatting from disclosing raw key bytes.
func (s SecretBytes) GoString() string {
	if len(s.value) == 0 {
		return `config.SecretBytes{}`
	}
	return `config.SecretBytes{"` + redactedMarker + `"}`
}

// MarshalText masks the key material during text/JSON encoding.
func (s SecretBytes) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

// LogValue ensures log/slog always logs the redaction marker.
func (s SecretBytes) LogValue() slog.Value {
	return slog.StringValue(s.String())
}

// RedactDSN strips credentials from PostgreSQL URL or key=value connection
// strings while retaining host, port, and database name for diagnostics.
func RedactDSN(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "://") {
		parsed, err := url.Parse(trimmed)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			return redactedMarker
		}
		if parsed.User != nil {
			username := parsed.User.Username()
			if _, hasPass := parsed.User.Password(); hasPass {
				parsed.User = url.UserPassword(username, "REDACTED")
			}
		}
		query := parsed.Query()
		for key := range query {
			lower := strings.ToLower(key)
			if lower == "password" || lower == "sslpassword" || lower == "passfile" {
				query.Set(key, "REDACTED")
			}
		}
		parsed.RawQuery = query.Encode()
		return parsed.String()
	}
	return redactKeyValueDSN(trimmed)
}

func redactKeyValueDSN(dsn string) string {
	// Parse space-separated libpq key=value tokens, respecting single-quoted values.
	var out []string
	i := 0
	for i < len(dsn) {
		for i < len(dsn) && (dsn[i] == ' ' || dsn[i] == '\t' || dsn[i] == '\r' || dsn[i] == '\n') {
			i++
		}
		if i >= len(dsn) {
			break
		}
		keyStart := i
		for i < len(dsn) && dsn[i] != '=' && dsn[i] != ' ' && dsn[i] != '\t' {
			i++
		}
		if i >= len(dsn) || dsn[i] != '=' {
			return redactedMarker
		}
		key := dsn[keyStart:i]
		i++ // skip '='
		valStart := i
		if i < len(dsn) && dsn[i] == '\'' {
			i++
			for i < len(dsn) {
				if dsn[i] == '\\' && i+1 < len(dsn) {
					i += 2
					continue
				}
				if dsn[i] == '\'' {
					i++
					break
				}
				i++
			}
		} else {
			for i < len(dsn) && dsn[i] != ' ' && dsn[i] != '\t' && dsn[i] != '\r' && dsn[i] != '\n' {
				i++
			}
		}
		val := dsn[valStart:i]
		lower := strings.ToLower(key)
		if lower == "password" || lower == "sslpassword" || lower == "passfile" {
			out = append(out, key+"="+redactedMarker)
		} else {
			out = append(out, key+"="+val)
		}
	}
	if len(out) == 0 {
		return redactedMarker
	}
	return strings.Join(out, " ")
}

// RedactEndpoint strips credentials and query strings from an HTTP/OTLP
// endpoint while retaining scheme, host, and path for diagnostics.
func RedactEndpoint(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if !strings.Contains(trimmed, "://") {
		return trimmed
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return redactedMarker
	}
	if parsed.User != nil {
		parsed.User = nil
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	return parsed.String()
}
