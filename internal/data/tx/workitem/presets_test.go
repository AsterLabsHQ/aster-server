package workitem

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

type presetRow func(...any) error

func (scan presetRow) Scan(dest ...any) error { return scan(dest...) }

func TestScanRecordPreset(t *testing.T) {
	when := time.Date(2026, 12, 26, 12, 0, 0, 0, time.FixedZone("UTC+8", 8*60*60))
	var policy, groups []byte
	row := presetRow(func(dest ...any) error {
		if len(dest) != 12 || dest[10] != &policy || dest[11] != &groups {
			t.Fatal("write policy must follow the preset columns")
		}
		*dest[0].(*string) = "preset"
		*dest[5].(*int64) = 3
		*dest[7].(*time.Time) = when
		*dest[8].(*time.Time) = when
		*dest[9].(*[]byte) = []byte(`{"points":42}`)
		return nil
	})
	item, err := ScanRecordPreset(row, &policy, &groups)
	if err != nil || item.ID != "preset" || item.Revision != 3 || string(item.Values["points"]) != "42" ||
		item.CreatedAt != when.UTC() || item.UpdatedAt != when.UTC() {
		t.Fatalf("scanned preset = %+v, %v", item, err)
	}
	missing := presetRow(func(...any) error { return sql.ErrNoRows })
	if _, err := ScanRecordPreset(missing); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing preset error = %v", err)
	}
	broken := presetRow(func(dest ...any) error {
		*dest[9].(*[]byte) = []byte(`[]`)
		return nil
	})
	if _, err := ScanRecordPreset(broken); err == nil {
		t.Fatal("accepted a non-object preset")
	}
}
