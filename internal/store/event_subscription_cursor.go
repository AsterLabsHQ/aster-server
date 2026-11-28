package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
)

const (
	eventCursorVersion2     = 2
	eventCursorVersion3     = 3
	eventCursorPositionSize = 8
	// A v2 cursor contains the version, the GCM nonce, one position and the authentication tag.
	eventCursorV2Size           = 1 + 12 + eventCursorPositionSize + 16
	eventCursorMaxEventIDSize   = 128
	eventFeedCursorDomain       = "event-cursor-v3"
	webhookDeliveryCursorDomain = "webhook-delivery-cursor-v2"
)

type eventCursorAnchor struct {
	Position int64
	EventID  string
}

func (anchor eventCursorAnchor) valid() bool {
	return (anchor.Position == 0 && anchor.EventID == "") ||
		(anchor.Position > 0 && len(anchor.EventID) > 0 && len(anchor.EventID) <= eventCursorMaxEventIDSize)
}

func eventCursorScope(row eventSubscriptionRow, domain string) []byte {
	var epoch [8]byte
	binary.BigEndian.PutUint64(epoch[:], uint64(row.AuthorizationID))
	scope := []byte(domain + "\x00" + row.TenantID + "\x00" + row.ProjectID + "\x00" + row.ID + "\x00")
	return append(scope, epoch[:]...)
}

func subscriptionPositionCipher(key []byte, domain string) (cipher.AEAD, error) {
	// Derive an independent encryption key for each cursor domain.
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("event-cursor-encryption-v2\x00" + domain))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func encodeEventCursor(row eventSubscriptionRow, anchor eventCursorAnchor) (string, error) {
	if !anchor.valid() || anchor.Position < row.StartPosition {
		return "", fmt.Errorf("invalid event cursor anchor at position %d", anchor.Position)
	}
	aead, err := subscriptionPositionCipher(row.CursorKey, eventFeedCursorDomain)
	if err != nil {
		return "", err
	}
	payload := binary.BigEndian.AppendUint64(make([]byte, 0, eventCursorPositionSize+len(anchor.EventID)), uint64(anchor.Position))
	payload = append(payload, anchor.EventID...)
	envelope := aead.Seal([]byte{eventCursorVersion3}, nil, payload, eventCursorScope(row, eventFeedCursorDomain))
	return base64.RawURLEncoding.EncodeToString(envelope), nil
}

func sealSubscriptionPosition(row eventSubscriptionRow, position int64, domain string) (string, error) {
	aead, err := subscriptionPositionCipher(row.CursorKey, domain)
	if err != nil {
		return "", err
	}
	var offset [eventCursorPositionSize]byte
	binary.BigEndian.PutUint64(offset[:], uint64(position))
	var envelope [eventCursorV2Size]byte
	envelope[0] = eventCursorVersion2
	sealed := aead.Seal(envelope[:1], nil, offset[:], eventCursorScope(row, domain))
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func openSubscriptionPosition(row eventSubscriptionRow, encoded []byte, domain string) (int64, error) {
	badCursor := invalid("invalid_cursor", "事件分页标识无效或不属于此订阅")
	if len(encoded) != eventCursorV2Size || encoded[0] != eventCursorVersion2 {
		return 0, badCursor
	}
	aead, err := subscriptionPositionCipher(row.CursorKey, domain)
	if err != nil {
		return 0, err
	}
	offset, err := aead.Open(nil, nil, encoded[1:], eventCursorScope(row, domain))
	if err != nil || len(offset) != eventCursorPositionSize {
		return 0, badCursor
	}
	return int64(binary.BigEndian.Uint64(offset)), nil
}

func decodeEventCursor(row eventSubscriptionRow, cursor string) (eventCursorAnchor, error) {
	if cursor == "" {
		return row.startAnchor(), nil
	}
	badCursor := invalid("invalid_cursor", "事件分页标识无效或不属于此订阅")
	if len(cursor) < base64.RawURLEncoding.EncodedLen(eventCursorV2Size) ||
		len(cursor) > base64.RawURLEncoding.EncodedLen(eventCursorV2Size+eventCursorMaxEventIDSize) {
		return eventCursorAnchor{}, badCursor
	}
	encoded, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || len(encoded) < eventCursorV2Size || encoded[0] != eventCursorVersion3 ||
		base64.RawURLEncoding.EncodeToString(encoded) != cursor {
		return eventCursorAnchor{}, badCursor
	}
	aead, err := subscriptionPositionCipher(row.CursorKey, eventFeedCursorDomain)
	if err != nil {
		return eventCursorAnchor{}, err
	}
	payload, err := aead.Open(nil, nil, encoded[1:], eventCursorScope(row, eventFeedCursorDomain))
	if err != nil || len(payload) < eventCursorPositionSize {
		return eventCursorAnchor{}, badCursor
	}
	anchor := eventCursorAnchor{Position: int64(binary.BigEndian.Uint64(payload)), EventID: string(payload[eventCursorPositionSize:])}
	if !anchor.valid() || anchor.Position < row.StartPosition {
		return eventCursorAnchor{}, badCursor
	}
	return anchor, nil
}
