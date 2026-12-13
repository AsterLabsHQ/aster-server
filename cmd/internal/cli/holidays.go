package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
)

type holidayCalendarImporter interface {
	OperatorImportHolidayCalendar(ctx context.Context, region string, year int, input planningbiz.ReplaceHolidayCalendarInput) (planningbiz.HolidayCalendar, error)
}

func importHolidayCalendarFile(ctx context.Context, importer holidayCalendarImporter, region, yearText, path string) error {
	year, err := strconv.Atoi(yearText)
	if err != nil {
		return operatorInputError("YEAR must be an integer")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read holiday file: %w", err)
	}
	var payload struct {
		Region string                           `json:"region"`
		Year   int                              `json:"year"`
		Days   []planningbiz.HolidayCalendarDay `json:"days"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return operatorInputError("invalid holiday JSON file")
	}
	if payload.Region != "" && payload.Region != region {
		return operatorInputError("holiday file region does not match command argument")
	}
	if payload.Year != 0 && payload.Year != year {
		return operatorInputError("holiday file year does not match command argument")
	}
	saved, err := importer.OperatorImportHolidayCalendar(ctx, region, year, planningbiz.ReplaceHolidayCalendarInput{Days: payload.Days})
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "holiday calendar: %s %d revision=%d days=%d\n", saved.Region, saved.Year, saved.Revision, len(saved.Days))
	return nil
}
