package openplatform

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
)

func TestEventSubscriptionCursorHistoryAnchor(t *testing.T) {
	row := eventSubscriptionRow{
		EventSubscription: openplatformbiz.EventSubscription{ID: "subscription-a", ProjectID: "project-a"},
		TenantID:          "tenant-a",
		AuthorizationID:   42,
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
	member := eventFeedReader(openplatformbiz.EventActor{Subject: actor})
	otherMember := eventFeedReader(openplatformbiz.EventActor{Subject: other})
	installation := eventFeedReader(openplatformbiz.EventActor{Subject: installed})
	const position = 9876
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
	reversed := eventFeedCursor{Floor: position + 1, Delivered: anchor}
	if _, err := encodeEventCursor(row, reversed, member); err == nil {
		t.Fatal("the delivered sequence preceded the explicit floor")
	}
	if _, err := encodeEventCursor(row, eventFeedCursor{Floor: position, Delivered: anchor}, member); err == nil {
		t.Fatal("the delivered event may not also be its explicit start floor")
	}
	empty := row
	empty.StartSequence = 0
	for size := 0; size <= eventCursorMaxEventIDSize; size++ {
		state := eventFeedCursor{}
		if size > 0 {
			state.Delivered = eventCursorAnchor{Position: position, EventID: strings.Repeat("a", size)}
		}
		cursor := encode(empty, state, member)
		const wantEncodedSize = 274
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
	invalid(row, cursor[1:], member)
	invalid(row, cursor+"A", member)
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

	belowStart := row
	belowStart.StartSequence--
	invalid(row, encode(belowStart, belowStart.startFeedCursor(), eventFeedAudience{}), member)
	encoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || len(encoded) != eventFeedCursorSize || bytes.Contains(encoded, []byte(anchor.EventID)) {
		t.Fatalf("malformed or plaintext feed cursor envelope: %v", err)
	}
	encoded[len(encoded)-1] ^= 1
	invalid(row, base64.RawURLEncoding.EncodeToString(encoded), member)

	feedCipher, err := subscriptionPositionCipher(row.CursorKey, eventFeedCursorDomain)
	if err != nil {
		t.Fatal(err)
	}
	var invalidPayload [eventFeedCursorPayloadSize]byte
	binary.BigEndian.PutUint64(invalidPayload[:eventCursorPositionSize], position-1)
	binary.BigEndian.PutUint64(invalidPayload[eventCursorPositionSize:eventCursorEventIDLengthOffset], position)
	copy(invalidPayload[eventCursorAudienceOffset:], member[:])
	invalidPayload[eventCursorEventIDLengthOffset] = eventCursorMaxEventIDSize + 1
	sealInvalidPayload := func() string {
		sealed := feedCipher.Seal(nil, nil, invalidPayload[:], eventCursorScope(row, eventFeedCursorDomain))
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

	delivery, err := sealWebhookDeliveryCursor(row, position)
	if err != nil {
		t.Fatal(err)
	}
	if len(delivery) != 48 {
		t.Fatalf("delivery cursor length = %d, want 48", len(delivery))
	}
	tampered, err := base64.RawURLEncoding.DecodeString(delivery)
	if err != nil {
		t.Fatal(err)
	}
	tampered[0] ^= 1
	got, err := webhookDeliveryCursor(delivery, row)
	if err != nil || got != position {
		t.Fatalf("expected delivery position %d, got %d with %v", position, got, err)
	}
	invalid(row, delivery, member)
	for _, denied := range []string{cursor, delivery[1:], base64.RawURLEncoding.EncodeToString(tampered)} {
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
