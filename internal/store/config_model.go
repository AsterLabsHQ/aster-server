package store

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/definitionkit/configengine"
)

func defaultWorkflow() *Workflow {
	return configengine.DefaultWorkflow()
}

func decodeWorkflow(raw []byte) (*Workflow, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return defaultWorkflow(), nil
	}
	var result Workflow
	return &result, json.Unmarshal(raw, &result)
}

var configIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

const participantsRecordVisibility = "participants"

func configText(value string, max int) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= max
}

func indexBy[T any](items []T, id func(T) string) map[string]T {
	result := make(map[string]T, len(items))
	for _, item := range items {
		result[id(item)] = item
	}
	return result
}
