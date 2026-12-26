package workitem

import (
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestNormalizePresetFields(t *testing.T) {
	name, err := normalizePresetName("  Release Bug  ")
	if err != nil || name != "Release Bug" {
		t.Fatalf("normalizePresetName = (%q, %v), want (%q, nil)", name, err, "Release Bug")
	}
	for _, bad := range []string{"", "   ", strings.Repeat("a", 101), "bad\x00name"} {
		if _, err := normalizePresetName(bad); !errs.HasCode(err, "invalid_preset_name") {
			t.Fatalf("normalizePresetName(%q) err = %v, want invalid_preset_name", bad, err)
		}
	}

	desc, err := normalizePresetDescription("  " + strings.Repeat("中", 1000) + "  ")
	if err != nil || len([]rune(desc)) != 1000 {
		t.Fatalf("normalizePresetDescription valid 1000 runes failed: len=%d err=%v", len([]rune(desc)), err)
	}
	for _, bad := range []string{strings.Repeat("x", 1001), "bad\x00desc"} {
		if _, err := normalizePresetDescription(bad); !errs.HasCode(err, "invalid_preset_description") {
			t.Fatalf("normalizePresetDescription(%d) err = %v, want invalid_preset_description", len(bad), err)
		}
	}

	title, err := normalizePresetTitle("   ")
	if err != nil || title != "" {
		t.Fatalf("normalizePresetTitle blank = (%q, %v), want (\"\", nil)", title, err)
	}
	title, err = normalizePresetTitle("  Default Title  ")
	if err != nil || title != "Default Title" {
		t.Fatalf("normalizePresetTitle trimmed = (%q, %v), want (%q, nil)", title, err, "Default Title")
	}
	for _, bad := range []string{strings.Repeat("t", 201), "bad\x00title"} {
		if _, err := normalizePresetTitle(bad); !errs.HasCode(err, "invalid_title") {
			t.Fatalf("normalizePresetTitle(%d) err = %v, want invalid_title", len(bad), err)
		}
	}
}

func TestRecordPresetPaginationCursor(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	actor := workitembiz.Actor{Subject: subject, RequestID: "preset-cursor-test"}
	const presetID = "019b76da-a800-7afb-8cc7-19e3a0ae7731"

	limit, first, err := parseRecordPresetPagination(workitembiz.RecordPresetListQuery{TypeID: "story"}, actor, "proj-1")
	if err != nil || limit != 50 || first.ID != "" {
		t.Fatalf("initial pagination = (%d, %+v, %v)", limit, first, err)
	}
	token, err := encodeRecordPresetCursor(first.Scope, "release bug", presetID)
	if err != nil {
		t.Fatal(err)
	}
	limit, decoded, err := parseRecordPresetPagination(workitembiz.RecordPresetListQuery{TypeID: "story", Limit: 20, Cursor: token}, actor, "proj-1")
	if err != nil || limit != 20 || decoded.ID != presetID || decoded.SortKey != "release bug" {
		t.Fatalf("decoded pagination = (%d, %+v, %v)", limit, decoded, err)
	}
	// Scope mismatch across type or project must reject the cursor.
	if _, _, err := parseRecordPresetPagination(workitembiz.RecordPresetListQuery{TypeID: "bug", Cursor: token}, actor, "proj-1"); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("cross-type cursor err = %v, want invalid_cursor", err)
	}
	if _, _, err := parseRecordPresetPagination(workitembiz.RecordPresetListQuery{TypeID: "story", Cursor: token}, actor, "proj-2"); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("cross-project cursor err = %v, want invalid_cursor", err)
	}
	if _, _, err := parseRecordPresetPagination(workitembiz.RecordPresetListQuery{Cursor: "not-valid-base64!"}, actor, "proj-1"); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("malformed cursor err = %v, want invalid_cursor", err)
	}
	if _, _, err := parseRecordPresetPagination(workitembiz.RecordPresetListQuery{Cursor: strings.Repeat("a", maxRecordPresetCursorBytes+1)}, actor, "proj-1"); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("oversized cursor err = %v, want invalid_cursor", err)
	}
	// Long non-ASCII and JSON-escaped 100-rune names expand beyond 512 base64 bytes and must still paginate.
	for _, sortKey := range []string{strings.Repeat("预", 100), strings.Repeat("<", 100)} {
		longToken, err := encodeRecordPresetCursor(first.Scope, sortKey, presetID)
		if err != nil {
			t.Fatal(err)
		}
		_, decodedLong, err := parseRecordPresetPagination(workitembiz.RecordPresetListQuery{TypeID: "story", Cursor: longToken}, actor, "proj-1")
		if err != nil || decodedLong.SortKey != sortKey || decodedLong.ID != presetID {
			t.Fatalf("long cursor (%d bytes) decode = (%+v, %v)", len(longToken), decodedLong, err)
		}
	}
	nulToken, err := encodeRecordPresetCursor(first.Scope, "a\x00b", presetID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseRecordPresetPagination(workitembiz.RecordPresetListQuery{TypeID: "story", Cursor: nulToken}, actor, "proj-1"); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("NUL sortKey cursor err = %v, want invalid_cursor", err)
	}
	if _, _, err := parseRecordPresetPagination(workitembiz.RecordPresetListQuery{Limit: 101}, actor, "proj-1"); !errs.HasCode(err, "invalid_limit") {
		t.Fatalf("oversized limit err = %v, want invalid_limit", err)
	}
}
