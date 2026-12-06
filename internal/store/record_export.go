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

var recordExportColumnTitles = map[string]string{
	"__id": "工作项 ID", "__title": "名称", "__type": "工作项类型 ID", "__status": "状态 ID",
	"__parent": "父工作项", "__assignees": "执行成员 ID", "__schedule": "排期",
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
