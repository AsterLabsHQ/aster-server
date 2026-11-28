package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestEventSubscriptionCursorHistoryAnchor(t *testing.T) {
	row := eventSubscriptionRow{
		EventSubscription: EventSubscription{ID: "subscription-a", ProjectID: "project-a"},
		TenantID:          "tenant-a",
		AuthorizationID:   42,
		StartPosition:     200,
		StartEventID:      "private:enrollment",
		CursorKey:         bytes.Repeat([]byte{0x3c}, 32),
	}
	const position = 9876
	const v1 = "AAAAAAAAJpQcaMPRUhF6hO49WZQCX3k6UL2be3GsiXzPVEUpMmIzvQ"
	const v2 = "AgECAwQFBgcICQoLDEJYHkzom4YF8JTFJLvE3aoRQ3djWMalCw"
	verifyAnchor := func(row eventSubscriptionRow, cursor string, want eventCursorAnchor) {
		t.Helper()
		got, err := decodeEventCursor(row, cursor)
		if err != nil || got != want {
			t.Fatalf("anchor = %+v, error = %v, want %+v", got, err, want)
		}
	}
	start := eventCursorAnchor{Position: row.StartPosition, EventID: row.StartEventID}
	verifyAnchor(row, "", start)
	encode := func(row eventSubscriptionRow, anchor eventCursorAnchor) string {
		t.Helper()
		cursor, err := encodeEventCursor(row, anchor)
		if err != nil {
			t.Fatal(err)
		}
		return cursor
	}
	anchor := eventCursorAnchor{Position: position, EventID: "broker:event-at-page-end"}
	cursor := encode(row, anchor)
	verifyAnchor(row, cursor, anchor)
	verifyAnchor(row, encode(row, start), start)
	longAnchor := eventCursorAnchor{Position: position, EventID: strings.Repeat("a", 128)}
	verifyAnchor(row, encode(row, longAnchor), longAnchor)
	empty := row
	empty.StartPosition, empty.StartEventID = 0, ""
	verifyAnchor(empty, "", eventCursorAnchor{})
	verifyAnchor(empty, encode(empty, eventCursorAnchor{}), eventCursorAnchor{})
	if cursor == encode(row, anchor) {
		t.Fatal("v3 cursors for the same anchor must use distinct nonces")
	}
	invalid := func(row eventSubscriptionRow, cursor string) {
		t.Helper()
		_, err := decodeEventCursor(row, cursor)
		var domain *Error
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
		invalid(copy, cursor)
	}
	invalid(row, v1)
	invalid(row, v2)
	belowStart := row
	belowStart.StartPosition--
	invalid(row, encode(belowStart, eventCursorAnchor{Position: belowStart.StartPosition, EventID: belowStart.StartEventID}))
	encoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || len(encoded) == 0 || encoded[0] != 3 || bytes.Contains(encoded, []byte(anchor.EventID)) {
		t.Fatalf("malformed or plaintext v3 cursor envelope: %v", err)
	}
	encoded[len(encoded)-1] ^= 1
	invalid(row, base64.RawURLEncoding.EncodeToString(encoded))

	delivery, err := sealSubscriptionPosition(row, position, webhookDeliveryCursorDomain)
	if err != nil {
		t.Fatal(err)
	}
	scopeHash := sha256.Sum256([]byte("tenant-a\x00subscription-a"))
	scope := base64.RawURLEncoding.EncodeToString(scopeHash[:])
	legacyDelivery := base64.RawURLEncoding.EncodeToString([]byte(`{"scope":"` + scope + `","position":9876}`))
	for _, validDelivery := range []string{delivery, legacyDelivery} {
		got, err := webhookDeliveryCursor(validDelivery, row)
		if err != nil || got != position {
			t.Fatalf("expected delivery position %d, got %d with %v", position, got, err)
		}
	}
	invalid(row, delivery)
	_, err = webhookDeliveryCursor(cursor, row)
	var domain *Error
	if !errors.As(err, &domain) || domain.Code != "invalid_cursor" {
		t.Fatalf("delivery decoder accepted the feed cursor: %v", err)
	}
}
