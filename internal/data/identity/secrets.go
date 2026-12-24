package identity

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

// Secrets protects values that the database must not disclose. A nil value
// means that the deployment has no identity key.
type Secrets struct {
	aead   cipher.AEAD
	macKey []byte
}

func NewSecrets(key []byte) (*Secrets, error) {
	if len(key) == 0 {
		return nil, nil
	}
	if len(key) != 32 {
		return nil, errors.New("the identity key must contain 32 bytes")
	}
	derive := func(purpose string) []byte {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte("ones-identity-v1\x00" + purpose))
		return mac.Sum(nil)
	}
	block, err := aes.NewCipher(derive("encryption"))
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Secrets{aead: aead, macKey: derive("codes")}, nil
}

// WithSecrets enables the features that need the identity key.
func WithSecrets(secrets *Secrets) Option {
	return func(service *Service) { service.secrets = secrets }
}

func identityKeyRequired() error {
	return errs.Conflict("identity_key_not_configured", "部署未配置身份密钥，无法使用此功能")
}

// seal binds a value to the scope that names its row and column.
func (s *Secrets) seal(scope, value string) ([]byte, error) {
	if s == nil {
		return nil, identityKeyRequired()
	}
	return s.aead.Seal(nil, nil, []byte(value), []byte(scope)), nil
}

func (s *Secrets) open(scope string, sealed []byte) (string, error) {
	if s == nil {
		return "", identityKeyRequired()
	}
	value, err := s.aead.Open(nil, nil, sealed, []byte(scope))
	if err != nil {
		return "", errors.New("a sealed identity value does not match the identity key")
	}
	return string(value), nil
}
