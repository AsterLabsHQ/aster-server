package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

type stubHolidayCalendarImporter struct {
	region string
	year   int
	input  planningbiz.ReplaceHolidayCalendarInput
}

func (s *stubHolidayCalendarImporter) OperatorImportHolidayCalendar(_ context.Context, region string, year int, input planningbiz.ReplaceHolidayCalendarInput) (planningbiz.HolidayCalendar, error) {
	s.region, s.year, s.input = region, year, input
	return planningbiz.HolidayCalendar{Region: region, Year: year, Revision: 1, Days: input.Days}, nil
}

func TestImportHolidayCalendarFile(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "CN-2028.json")
	if err := os.WriteFile(validPath, []byte(`{"region":"CN","year":2028,"days":[{"date":"2028-01-01","working":false,"name":"元旦"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	stub := &stubHolidayCalendarImporter{}
	if err := importHolidayCalendarFile(t.Context(), stub, "CN", "2028", validPath); err != nil {
		t.Fatalf("valid import failed: %v", err)
	}
	if stub.region != "CN" || stub.year != 2028 || len(stub.input.Days) != 1 || stub.input.Days[0].Date != "2028-01-01" {
		t.Fatalf("unexpected imported payload: %+v", stub)
	}

	if err := importHolidayCalendarFile(t.Context(), stub, "US", "2028", validPath); err == nil {
		t.Fatal("expected mismatched region to fail")
	}
	if err := importHolidayCalendarFile(t.Context(), stub, "CN", "2027", validPath); err == nil {
		t.Fatal("expected mismatched year to fail")
	}
	if err := importHolidayCalendarFile(t.Context(), stub, "CN", "bad", validPath); err == nil {
		t.Fatal("expected non-integer year to fail")
	}
}
