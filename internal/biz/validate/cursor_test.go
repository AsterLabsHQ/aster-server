package validate

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestDecodeCursor(t *testing.T) {
	type position struct {
		ID string `json:"id"`
		At *int   `json:"at,omitempty"`
	}
	encode := func(body string) string { return base64.RawURLEncoding.EncodeToString([]byte(body)) }
	valid := encode(`{"id":"record"}`)
	var got position
	if !DecodeCursor(valid, len(valid), &got) || got.ID != "record" || got.At != nil {
		t.Fatalf("unexpected position %+v", got)
	}
	if DecodeCursor(valid, len(valid)-1, new(position)) {
		t.Fatal("accepted oversized cursor")
	}
	for _, value := range []string{
		"", "!", valid + "=", valid + "\n", encode(`null`), encode(`{}`),
		encode(`{"id":"record","v":1}`), encode(`{"id":"record","id":"record"}`),
		encode(`{"id":"record","at":null}`), encode(`{"ID":"record"}`),
		encode(`{"id":"record"}{}`),
	} {
		if DecodeCursor(value, 512, new(position)) {
			t.Errorf("accepted malformed cursor %q", value)
		}
	}
}

func TestValidCursorDigest(t *testing.T) {
	valid := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	if !ValidCursorDigest(valid) {
		t.Fatal("rejected digest")
	}
	for _, value := range []string{"", valid + "=", valid[1:], strings.Repeat("!", len(valid)), valid[:len(valid)-1] + "B"} {
		if ValidCursorDigest(value) {
			t.Errorf("accepted malformed digest %q", value)
		}
	}
}
