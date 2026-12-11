package openplatform

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/platform/errs"
)

const (
	eventCursorVersion2     = 2
	eventCursorVersion4     = 4
	eventCursorVersion5     = 5
	eventCursorPositionSize = 8
	// A v2 cursor contains the version, the GCM nonce, one position and the authentication tag.
	eventCursorV2Size         = 1 + 12 + eventCursorPositionSize + 16
	eventCursorMaxEventIDSize = 128
	// The feed payload contains a floor, a delivered anchor, and the reader.
	eventCursorEventIDLengthOffset = 2 * eventCursorPositionSize
	eventCursorEventIDOffset       = eventCursorEventIDLengthOffset + 1
	eventCursorAudienceOffset      = eventCursorEventIDOffset + eventCursorMaxEventIDSize
	eventFeedCursorPayloadSize     = eventCursorAudienceOffset + sha256.Size
	eventFeedCursorSize            = 1 + 12 + eventFeedCursorPayloadSize + 16
	legacyFeedCursorDomain         = "event-cursor-v4"
	eventFeedCursorDomain          = "event-cursor-v5"
	webhookDeliveryCursorDomain    = "webhook-delivery-cursor-v2"
)

type eventCursorAnchor struct {
	Position int64
	EventID  string
}

func (anchor eventCursorAnchor) valid() bool {
	return (anchor.Position == 0 && anchor.EventID == "") ||
		(anchor.Position > 0 && len(anchor.EventID) > 0 && len(anchor.EventID) <= eventCursorMaxEventIDSize)
}

type eventFeedCursor struct {
	Floor     int64
	Delivered eventCursorAnchor
	legacy    bool
}

func (c eventFeedCursor) valid(start int64) bool {
	return c.Floor >= start && c.Delivered.valid() &&
		(c.Delivered.Position == 0 || c.Delivered.Position > c.Floor)
}

func (c eventFeedCursor) position() int64 {
	return max(c.Floor, c.Delivered.Position)
}

type eventFeedAudience [sha256.Size]byte

func eventFeedReader(actor EventActor) eventFeedAudience {
	if actor.Subject.Kind() == authz.Installation {
		return sha256.Sum256([]byte("installation\x00" + actor.Subject.InstallationID()))
	}
	return sha256.Sum256([]byte("member\x00" + actor.Subject.MemberID()))
}

func (row eventSubscriptionRow) startFeedCursor() eventFeedCursor {
	return eventFeedCursor{Floor: row.StartSequence}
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

func encodeEventCursor(row eventSubscriptionRow, cursor eventFeedCursor, audience eventFeedAudience) (string, error) {
	if cursor.legacy || !cursor.valid(row.StartSequence) || (audience == (eventFeedAudience{}) && cursor != row.startFeedCursor()) {
		return "", fmt.Errorf("invalid feed cursor state: floor %d, delivered position %d", cursor.Floor, cursor.Delivered.Position)
	}
	aead, err := subscriptionPositionCipher(row.CursorKey, eventFeedCursorDomain)
	if err != nil {
		return "", err
	}
	var payload [eventFeedCursorPayloadSize]byte
	binary.BigEndian.PutUint64(payload[:eventCursorPositionSize], uint64(cursor.Floor))
	binary.BigEndian.PutUint64(payload[eventCursorPositionSize:eventCursorEventIDLengthOffset], uint64(cursor.Delivered.Position))
	payload[eventCursorEventIDLengthOffset] = byte(len(cursor.Delivered.EventID))
	copy(payload[eventCursorEventIDOffset:eventCursorAudienceOffset], cursor.Delivered.EventID)
	copy(payload[eventCursorAudienceOffset:], audience[:])
	var envelope [eventFeedCursorSize]byte
	envelope[0] = eventCursorVersion5
	sealed := aead.Seal(envelope[:1], nil, payload[:], eventCursorScope(row, eventFeedCursorDomain))
	return base64.RawURLEncoding.EncodeToString(sealed), nil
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
	badCursor := errs.Invalid("invalid_cursor", "事件分页标识无效或不属于此订阅")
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

func decodeEventCursor(row eventSubscriptionRow, cursor string, audience eventFeedAudience) (eventFeedCursor, error) {
	if cursor == "" {
		return row.startFeedCursor(), nil
	}
	badCursor := errs.Invalid("invalid_cursor", "事件分页标识无效或不属于此订阅")
	if len(cursor) != base64.RawURLEncoding.EncodedLen(eventFeedCursorSize) {
		return eventFeedCursor{}, badCursor
	}
	encoded, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || len(encoded) != eventFeedCursorSize ||
		base64.RawURLEncoding.EncodeToString(encoded) != cursor {
		return eventFeedCursor{}, badCursor
	}
	start, domain := row.startFeedCursor(), eventFeedCursorDomain
	switch encoded[0] {
	case eventCursorVersion4:
		start = eventFeedCursor{Floor: row.StartPosition, legacy: true}
		domain = legacyFeedCursorDomain
	case eventCursorVersion5:
	default:
		return eventFeedCursor{}, badCursor
	}
	aead, err := subscriptionPositionCipher(row.CursorKey, domain)
	if err != nil {
		return eventFeedCursor{}, err
	}
	payload, err := aead.Open(nil, nil, encoded[1:], eventCursorScope(row, domain))
	if err != nil || len(payload) != eventFeedCursorPayloadSize {
		return eventFeedCursor{}, badCursor
	}
	idLength := int(payload[eventCursorEventIDLengthOffset])
	if idLength > eventCursorMaxEventIDSize {
		return eventFeedCursor{}, badCursor
	}
	idEnd := eventCursorEventIDOffset + idLength
	for _, padding := range payload[idEnd:eventCursorAudienceOffset] {
		if padding != 0 {
			return eventFeedCursor{}, badCursor
		}
	}
	state := eventFeedCursor{
		Floor: int64(binary.BigEndian.Uint64(payload[:eventCursorPositionSize])),
		Delivered: eventCursorAnchor{
			Position: int64(binary.BigEndian.Uint64(payload[eventCursorPositionSize:eventCursorEventIDLengthOffset])),
			EventID:  string(payload[eventCursorEventIDOffset:idEnd]),
		},
		legacy: start.legacy,
	}
	var reader eventFeedAudience
	copy(reader[:], payload[eventCursorAudienceOffset:])
	// A reader-neutral token can only carry the enrollment floor, never delivered data.
	if !state.valid(start.Floor) || (reader == (eventFeedAudience{}) && state != start) ||
		(reader != (eventFeedAudience{}) && reader != audience) {
		return eventFeedCursor{}, badCursor
	}
	return state, nil
}
