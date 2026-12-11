package openplatform

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/platform/errs"
)

func TestEventSubscriptionCursorHistoryAnchor(t *testing.T) {
	row := eventSubscriptionRow{
		EventSubscription: EventSubscription{ID: "subscription-a", ProjectID: "project-a"},
		TenantID:          "tenant-a",
		AuthorizationID:   42,
		StartPosition:     200,
		StartSequence:     12,
		CursorKey:         bytes.Repeat([]byte{0x3c}, 32),
	}
	actor, err := authz.NewMemberSubject("tenant-a", "reader-a")
	if err != nil {
		t.Fatal(err)
	}
	other, err := authz.NewMemberSubject("tenant-a", "reader-b")
	if err != nil {
		t.Fatal(err)
	}
	installed, err := authz.NewInstallationSubject("tenant-a", "application-a", "reader-a")
	if err != nil {
		t.Fatal(err)
	}
	member := eventFeedReader(EventActor{Subject: actor})
	otherMember := eventFeedReader(EventActor{Subject: other})
	installation := eventFeedReader(EventActor{Subject: installed})
	const position = 9876
	const v1 = "AAAAAAAAJpQcaMPRUhF6hO49WZQCX3k6UL2be3GsiXzPVEUpMmIzvQ"
	const v2 = "AgECAwQFBgcICQoLDEJYHkzom4YF8JTFJLvE3aoRQ3djWMalCw"
	verifyCursor := func(row eventSubscriptionRow, cursor string, audience eventFeedAudience, want eventFeedCursor) {
		t.Helper()
		got, err := decodeEventCursor(row, cursor, audience)
		if err != nil || got != want {
			t.Fatalf("cursor state = %+v, error = %v, want %+v", got, err, want)
		}
	}
	start := row.startFeedCursor()
	encode := func(row eventSubscriptionRow, state eventFeedCursor, audience eventFeedAudience) string {
		t.Helper()
		cursor, err := encodeEventCursor(row, state, audience)
		if err != nil {
			t.Fatal(err)
		}
		return cursor
	}
	startToken := encode(row, start, eventFeedAudience{})
	for _, audience := range []eventFeedAudience{member, otherMember, installation} {
		verifyCursor(row, "", audience, start)
		verifyCursor(row, startToken, audience, start)
	}
	anchor := eventCursorAnchor{Position: position, EventID: "broker:event-at-page-end"}
	state := eventFeedCursor{Floor: row.StartSequence + 10, Delivered: anchor}
	cursor := encode(row, state, member)
	verifyCursor(row, cursor, member, state)
	// This token uses the original v4 payload, key derivation and AAD.
	const legacyV4 = "BAECAwQFBgcICQoLDNKa2b0myWVng_UBHDLmaFTWk7_LDrpfz1ceBWnuXPHuIR7OhVNeo5spDkSshtF5XXOBA2oN_QnjDrx-X47bpXlS3C5PVWv0dThwZYNHCiPP47D6w0PAhqbuB-U7SFSs4F88EkpbPnB_xbrR_a2OrmD8LtRBZ6w4OyQ7CfeeHoMKX3j0xXxOCzRfkiHrmCy-pOJpwiYE2NPPWHHET1AjXHo2nJDgUj2ef41x9L1FTmuD_woeTJs2icFYpOtv9rN-BcI"
	verifyCursor(row, legacyV4, member, eventFeedCursor{Floor: row.StartPosition + 10, Delivered: anchor, legacy: true})
	reversed := eventFeedCursor{Floor: position + 1, Delivered: anchor}
	if _, err := encodeEventCursor(row, reversed, member); err == nil {
		t.Fatal("the delivered sequence preceded the explicit floor")
	}
	if _, err := encodeEventCursor(row, eventFeedCursor{Floor: position, Delivered: anchor}, member); err == nil {
		t.Fatal("the delivered event may not also be its explicit start floor")
	}
	empty := row
	empty.StartPosition = 0
	empty.StartSequence = 0
	for size := 0; size <= eventCursorMaxEventIDSize; size++ {
		state := eventFeedCursor{}
		if size > 0 {
			state.Delivered = eventCursorAnchor{Position: position, EventID: strings.Repeat("a", size)}
		}
		cursor := encode(empty, state, member)
		const wantEncodedSize = 275
		if len(cursor) != wantEncodedSize || len(startToken) != wantEncodedSize {
			t.Fatalf("cursor for %d ID bytes has %d characters, start has %d, want %d", size, len(cursor), len(startToken), wantEncodedSize)
		}
		verifyCursor(empty, cursor, member, state)
	}
	if cursor == encode(row, state, member) {
		t.Fatal("cursors for the same anchor must use distinct nonces")
	}
	invalid := func(row eventSubscriptionRow, cursor string, audience eventFeedAudience) {
		t.Helper()
		_, err := decodeEventCursor(row, cursor, audience)
		var domain *errs.Error
		if !errors.As(err, &domain) || domain.Code != "invalid_cursor" {
			t.Fatalf("expected invalid cursor, got %v", err)
		}
	}
	for _, mutate := range []func(*eventSubscriptionRow){
		func(copy *eventSubscriptionRow) { copy.TenantID = "tenant-b" },
		func(copy *eventSubscriptionRow) { copy.ProjectID = "project-b" },
		func(copy *eventSubscriptionRow) { copy.ID = "subscription-b" },
		func(copy *eventSubscriptionRow) { copy.AuthorizationID++ },
		func(copy *eventSubscriptionRow) { copy.CursorKey = bytes.Repeat([]byte{0x7c}, 32) },
	} {
		copy := row
		mutate(&copy)
		invalid(copy, cursor, member)
	}
	invalid(row, cursor, otherMember)
	invalid(row, cursor, installation)
	invalid(row, v1, member)
	invalid(row, v2, member)
	const v3Domain = "event-cursor-v3"
	v3Cipher, err := subscriptionPositionCipher(row.CursorKey, v3Domain)
	if err != nil {
		t.Fatal(err)
	}
	v3Payload := binary.BigEndian.AppendUint64(nil, uint64(anchor.Position))
	v3Payload = append(v3Payload, anchor.EventID...)
	v3Envelope := v3Cipher.Seal([]byte{3}, nil, v3Payload, eventCursorScope(row, v3Domain))
	invalid(row, base64.RawURLEncoding.EncodeToString(v3Envelope), member)

	belowStart := row
	belowStart.StartSequence--
	invalid(row, encode(belowStart, belowStart.startFeedCursor(), eventFeedAudience{}), member)
	encoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || len(encoded) != eventFeedCursorSize || encoded[0] != eventCursorVersion5 || bytes.Contains(encoded, []byte(anchor.EventID)) {
		t.Fatalf("malformed or plaintext feed cursor envelope: %v", err)
	}
	encoded[len(encoded)-1] ^= 1
	invalid(row, base64.RawURLEncoding.EncodeToString(encoded), member)

	feedCipher, err := subscriptionPositionCipher(row.CursorKey, eventFeedCursorDomain)
	if err != nil {
		t.Fatal(err)
	}
	var invalidPayload [eventFeedCursorPayloadSize]byte
	binary.BigEndian.PutUint64(invalidPayload[:eventCursorPositionSize], position)
	binary.BigEndian.PutUint64(invalidPayload[eventCursorPositionSize:eventCursorEventIDLengthOffset], position)
	copy(invalidPayload[eventCursorAudienceOffset:], member[:])
	invalidPayload[eventCursorEventIDLengthOffset] = eventCursorMaxEventIDSize + 1
	sealInvalidPayload := func() string {
		sealed := feedCipher.Seal([]byte{eventCursorVersion5}, nil, invalidPayload[:], eventCursorScope(row, eventFeedCursorDomain))
		return base64.RawURLEncoding.EncodeToString(sealed)
	}
	invalid(row, sealInvalidPayload(), member)
	invalidPayload[eventCursorEventIDLengthOffset] = 1
	invalidPayload[eventCursorEventIDOffset] = 'a'
	invalidPayload[eventCursorEventIDOffset+1] = 'b'
	invalid(row, sealInvalidPayload(), member)
	invalidPayload[eventCursorEventIDOffset+1] = 0
	clear(invalidPayload[eventCursorAudienceOffset:])
	invalid(row, sealInvalidPayload(), member)

	delivery, err := sealSubscriptionPosition(row, position, webhookDeliveryCursorDomain)
	if err != nil {
		t.Fatal(err)
	}
	scopeHash := sha256.Sum256([]byte("tenant-a\x00subscription-a"))
	scope := base64.RawURLEncoding.EncodeToString(scopeHash[:])
	legacyDelivery := base64.RawURLEncoding.EncodeToString([]byte(`{"scope":"` + scope + `","position":9876}`))
	got, err := webhookDeliveryCursor(delivery, row)
	if err != nil || got != position {
		t.Fatalf("expected delivery position %d, got %d with %v", position, got, err)
	}
	invalid(row, delivery, member)
	for _, denied := range []string{cursor, legacyDelivery} {
		_, err := webhookDeliveryCursor(denied, row)
		var domain *errs.Error
		if !errors.As(err, &domain) || domain.Code != "invalid_cursor" {
			t.Fatalf("delivery cursor decoder accepted the wrong format: %v", err)
		}
	}
	otherSubscription := row
	otherSubscription.ID = "subscription-b"
	_, err = webhookDeliveryCursor(delivery, otherSubscription)
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Code != "invalid_cursor" {
		t.Fatalf("delivery cursor decoder accepted another subscription's cursor: %v", err)
	}
}
