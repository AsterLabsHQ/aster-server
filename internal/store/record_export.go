package store

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxRecordExportBytes = 10 << 20

type RecordExportResult struct {
	CSV         []byte
	Content     []byte
	ContentType string
	Filename    string
	Count       int
}

type recordExportMetadata struct {
	scheduleStruct *Schedule
	parentID       string
	relations      map[string][]string
}

func safeRecordCSVText(value string) string {
	trimmed := strings.TrimLeftFunc(value, func(char rune) bool {
		return unicode.Is(unicode.Cf, char) || unicode.IsSpace(char) && char != '\t' && char != '\r' && char != '\n'
	})
	first, _ := utf8.DecodeRuneInString(trimmed)
	switch first {
	case '=', '+', '-', '@', '＝', '＋', '－', '＠', '\t', '\r', '\n':
		return "'" + value
	default:
		return value
	}
}
