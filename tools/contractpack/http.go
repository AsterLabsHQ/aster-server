package contractpack

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode/utf8"
)

const closedResponsePropertyAdded = "closed-response-property-added"

// Compare resolved schema locations once, even when several operations share
// the same document. Deletions and type changes are left to oasdiff.
func (r *report) compareClosedResponses(previous, current []byte) error {
	before, err := AnalyzeObjects(previous)
	if err != nil {
		return fmt.Errorf("previous openapi.yaml: %w", err)
	}
	after, err := AnalyzeObjects(current)
	if err != nil {
		return fmt.Errorf("current openapi.yaml: %w", err)
	}
	for path, object := range after {
		old := before[path]
		if !object.ClosedResponse || !old.ClosedResponse {
			continue
		}
		for name := range object.Properties {
			if !old.Properties[name] {
				r.add("http", path, closedResponsePropertyAdded, fmt.Sprintf("闭合响应对象新增属性 %q", name))
			}
		}
	}
	return nil
}

// Only retain the contract fields from oasdiff changelog. Source paths and
// line numbers depend on the checkout and must not enter the artifact.
type oasChange struct {
	ID          string `json:"id"`
	Text        string `json:"text"`
	Level       int    `json:"level"`
	Operation   string `json:"operation"`
	OperationID string `json:"operationId"`
	Path        string `json:"path"`
	Section     string `json:"section"`
}

func readHTTP(path string) (changes, breaking []Change, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	if !utf8.Valid(data) {
		return nil, nil, fmt.Errorf("oasdiff: invalid UTF-8 in %s", path)
	}
	var entries []oasChange
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, nil, fmt.Errorf("oasdiff: %w", err)
	}
	// Emit arrays even for a nil changelog.
	changes, breaking = make([]Change, 0, len(entries)), []Change{}
	for i, entry := range entries {
		// INFO and WARN are reported alongside ERR, only ERR is breaking.
		if strings.TrimSpace(entry.ID) == "" || strings.TrimSpace(entry.Text) == "" || entry.Level < 1 || entry.Level > 3 {
			return nil, nil, fmt.Errorf("oasdiff: invalid id, text or level at index %d", i)
		}
		location := entry.Path
		if entry.Operation != "" {
			if !strings.HasPrefix(entry.Path, "/") {
				return nil, nil, fmt.Errorf("oasdiff: invalid operation path at index %d", i)
			}
			location = strings.ToUpper(entry.Operation) + " " + entry.Path
		} else if location == "" {
			// Document-wide rules can identify only a section, e.g. servers.
			location = entry.Section
		}
		if strings.TrimSpace(location) == "" {
			return nil, nil, fmt.Errorf("oasdiff: missing location at index %d", i)
		}
		change := Change{
			Category: "http", Kind: entry.ID, Path: location,
			OperationID: &entry.OperationID, Detail: entry.Text,
		}
		changes = append(changes, change)
		if entry.Level == 3 {
			breaking = append(breaking, change)
		}
	}
	return changes, breaking, nil
}

// ReportHTTP summarizes a merge-base comparison before any master artifact
// exists. It is separate from the first publication's empty diff.json.
func ReportHTTP(path string) ([]byte, error) {
	changes, breaking, err := readHTTP(path)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(changes, compareChange)
	slices.SortFunc(breaking, compareChange)
	return canonical(map[string][]Change{"breaking": breaking, "changes": changes})
}
