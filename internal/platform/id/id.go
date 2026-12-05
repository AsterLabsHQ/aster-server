// Package id provides canonical UUIDv7 system identity generation/validation
// and request correlation ID generation.
package id

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// ErrInvalidUUIDv7 indicates a value is not a canonical lowercase RFC4122 UUIDv7.
var ErrInvalidUUIDv7 = errors.New("invalid canonical UUIDv7")

// Generator allocates system entity identifiers.
type Generator interface {
	NewUUIDv7() (uuid.UUID, error)
	NewString() (string, error)
}

// UUIDv7Generator is the default RFC 9562 UUIDv7 generator.
type UUIDv7Generator struct{}

// Default returns the standard UUIDv7 generator.
func Default() Generator {
	return UUIDv7Generator{}
}

// NewUUIDv7 generates a new RFC 9562 UUIDv7.
func (UUIDv7Generator) NewUUIDv7() (uuid.UUID, error) {
	return NewUUIDv7()
}

// NewString generates a new canonical lowercase UUIDv7 string.
func (UUIDv7Generator) NewString() (string, error) {
	return NewString()
}

// NewUUIDv7 generates a new RFC 9562 UUIDv7.
func NewUUIDv7() (uuid.UUID, error) {
	value, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, fmt.Errorf("generate system ID: %w", err)
	}
	return value, nil
}

// NewString generates a new canonical lowercase UUIDv7 string.
func NewString() (string, error) {
	value, err := NewUUIDv7()
	if err != nil {
		return "", err
	}
	return value.String(), nil
}

// ParseUUIDv7 parses value and rejects anything other than canonical lowercase RFC4122 UUIDv7.
func ParseUUIDv7(value string) (uuid.UUID, error) {
	parsed, err := uuid.Parse(value)
	if err != nil || parsed.Version() != 7 || parsed.Variant() != uuid.RFC4122 || parsed.String() != value {
		return uuid.Nil, ErrInvalidUUIDv7
	}
	return parsed, nil
}

// IsValidUUIDv7 reports whether value is a canonical lowercase RFC4122 UUIDv7.
func IsValidUUIDv7(value string) bool {
	_, err := ParseUUIDv7(value)
	return err == nil
}

// NewRequestID generates a 128-bit random lowercase hex request identifier (32 hex chars).
func NewRequestID() (string, error) {
	var data [16]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", fmt.Errorf("generate request ID: %w", err)
	}
	return hex.EncodeToString(data[:]), nil
}
