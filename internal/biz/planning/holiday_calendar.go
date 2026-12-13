package planning

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

var holidayRegionPattern = regexp.MustCompile(`^[A-Z]{2}(-[A-Z0-9]{1,10})?$`)

const (
	MinHolidayCalendarYear = 1970
	MaxHolidayCalendarYear = 2100
	maxHolidayCalendarDays = 366
	maxHolidayNameRunes    = 120
)

// HolidayCalendarDay represents a single holiday or compensatory workday entry.
type HolidayCalendarDay struct {
	Date    string `json:"date"`
	Working bool   `json:"working"`
	Name    string `json:"name"`
}

// HolidayCalendarSummary summarizes a persisted regional holiday calendar year.
type HolidayCalendarSummary struct {
	Region    string    `json:"region"`
	Year      int       `json:"year"`
	Revision  int64     `json:"revision"`
	DayCount  int       `json:"dayCount"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// HolidayCalendar holds the full definition of one regional holiday calendar year.
type HolidayCalendar struct {
	Region    string               `json:"region"`
	Year      int                  `json:"year"`
	Revision  int64                `json:"revision"`
	UpdatedAt time.Time            `json:"updatedAt"`
	Days      []HolidayCalendarDay `json:"days"`
}

// ReplaceHolidayCalendarInput replaces all holiday entries for one (region, year).
type ReplaceHolidayCalendarInput struct {
	Days []HolidayCalendarDay `json:"days"`
}

// RegionalHolidayEntry stores one day's override in a RegionalHolidayLookup.
type RegionalHolidayEntry struct {
	Working bool
	Name    string
}

// RegionalHolidayLookup is an immutable transaction-snapshot lookup of all
// loaded holiday years and day overrides for a region.
type RegionalHolidayLookup struct {
	Years map[int]bool
	Days  map[int64]RegionalHolidayEntry
}

// HasYear reports whether regional holiday data exists for year.
func (lookup *RegionalHolidayLookup) HasYear(year int) bool {
	return lookup != nil && lookup.Years[year]
}

// Find returns the holiday override for dayNumber if one exists.
func (lookup *RegionalHolidayLookup) Find(dayNumber int64) (RegionalHolidayEntry, bool) {
	if lookup == nil {
		return RegionalHolidayEntry{}, false
	}
	entry, ok := lookup.Days[dayNumber]
	return entry, ok
}

// ValidHolidayRegion reports whether region matches the uppercase region code format.
func ValidHolidayRegion(region string) bool {
	return holidayRegionPattern.MatchString(region)
}

// WorkCalendarDayNumber converts a calendar date into a UTC day index.
func WorkCalendarDayNumber(day time.Time) int64 {
	year, month, date := day.Date()
	return time.Date(year, month, date, 0, 0, 0, 0, time.UTC).Unix() / 86400
}

func validCalendarDate(value string) bool {
	if value == "" {
		return false
	}
	parsed, err := time.Parse(time.DateOnly, value)
	return err == nil && parsed.Year() > 0 && parsed.Format(time.DateOnly) == value
}

// NormalizeHolidayCalendarInput trims, validates, deduplicates, and sorts a holiday calendar payload.
func NormalizeHolidayCalendarInput(region string, year int, input ReplaceHolidayCalendarInput) (string, int, []HolidayCalendarDay, error) {
	region = strings.TrimSpace(region)
	if !ValidHolidayRegion(region) {
		return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayRegion, "节假日地区编码须为大写字母及可选地区后缀，例如 CN 或 CN-HK")
	}
	if year < MinHolidayCalendarYear || year > MaxHolidayCalendarYear {
		return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayYear, "节假日年份须在 1970 至 2100 之间")
	}
	if len(input.Days) > maxHolidayCalendarDays {
		return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayCalendar, "单年节假日条目最多 366 条")
	}
	seen := make(map[string]struct{}, len(input.Days))
	days := make([]HolidayCalendarDay, 0, len(input.Days))
	for _, day := range input.Days {
		dateText := strings.TrimSpace(day.Date)
		if !validCalendarDate(dateText) {
			return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayCalendar, "节假日日期须为有效的 YYYY-MM-DD 格式")
		}
		parsed, _ := time.Parse(time.DateOnly, dateText)
		if parsed.Year() != year {
			return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayCalendar, "节假日日期须全部落在指定年份内")
		}
		if _, dup := seen[dateText]; dup {
			return "", 0, nil, errs.Invalid(errs.CodeDuplicateHolidayDate, "同一年份内不能包含重复的节假日日期")
		}
		seen[dateText] = struct{}{}
		name := strings.TrimSpace(day.Name)
		if name == "" || utf8.RuneCountInString(name) > maxHolidayNameRunes {
			return "", 0, nil, errs.Invalid(errs.CodeInvalidHolidayCalendar, "节假日名称不能为空且不超过 120 个字符")
		}
		days = append(days, HolidayCalendarDay{Date: dateText, Working: day.Working, Name: name})
	}
	slices.SortFunc(days, func(left, right HolidayCalendarDay) int {
		return strings.Compare(left.Date, right.Date)
	})
	return region, year, days, nil
}

// CalendarSession carries the account proof for a platform calendar change.
// The token is checked against live grants in the write transaction.
type CalendarSession struct{ token string }

func NewCalendarSession(token string) CalendarSession { return CalendarSession{token: token} }

func (s CalendarSession) Token() string { return s.token }
