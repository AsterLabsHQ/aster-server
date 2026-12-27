package event

import (
	"bytes"
	"encoding/json"
	"math/big"
	"time"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

// A nil policy slice means no evidence. An empty, non-nil slice is an
// affirmative statement from the definition owner that no restriction applies.
type TypeFacts struct {
	ID, Visibility string
	ReadGroups     []string
	Rules          []VisibilityRule
	Fields         map[string]FieldFacts
}

type FieldFacts struct {
	Roles  []string `json:"roles"`
	Groups []string `json:"groups"`
}

type RecordFacts struct {
	ProjectID, ID, TypeID                     string
	SpaceID, WorkflowID                       string
	Revision, RecoveredRevision, FlowRevision int64
	DeletedAt                                 *time.Time
	Archived                                  bool
	Values                                    map[string]json.RawMessage
	Type                                      TypeFacts
}

type VisibilityRule struct {
	Match      string                `json:"match"`
	Conditions []VisibilityCondition `json:"conditions"`
}

type VisibilityCondition struct {
	FieldID  string          `json:"fieldId"`
	Operator string          `json:"operator"`
	Value    json.RawMessage `json:"value"`
}

func (t TypeFacts) public(id string) bool {
	return id != "" && t.ID == id && t.Visibility == "project" && t.ReadGroups != nil && len(t.ReadGroups) == 0
}

func (t TypeFacts) publicField(id string) bool {
	f := t.Fields[id]
	return f.Roles != nil && len(f.Roles) == 0 && f.Groups != nil && len(f.Groups) == 0
}

func (r RecordFacts) public(project, id string) bool {
	if project == "" || r.ProjectID != project || r.ID != id || !platformid.IsValidUUIDv7(id) ||
		!r.Type.public(r.TypeID) || r.Type.Rules == nil || r.Values == nil {
		return false
	}
	// An application has no member identity. Any matching audience rule
	// requires member evidence, regardless of which selectors it contains.
	for _, rule := range r.Type.Rules {
		if rule.matches(r.Values) {
			return false
		}
	}
	return true
}

func (r VisibilityRule) matches(values map[string]json.RawMessage) bool {
	if (r.Match != "all" && r.Match != "any") || len(r.Conditions) == 0 {
		return true
	}
	all := r.Match == "all"
	for _, c := range r.Conditions {
		if c.matches(values[c.FieldID]) != all {
			return !all
		}
	}
	return all
}

func (c VisibilityCondition) matches(raw json.RawMessage) bool {
	value := bytes.TrimSpace(raw)
	empty := len(value) == 0 || string(value) == "null" || string(value) == `""`
	switch c.Operator {
	case "is_empty":
		return empty
	case "is_not_empty":
		return !empty
	case "equals", "not_equals":
		if empty || len(c.Value) == 0 {
			return false
		}
		return equalScalar(value, bytes.TrimSpace(c.Value)) == (c.Operator == "equals")
	default:
		return false
	}
}

// Published visibility operands are text, numbers or booleans. Compare
// numeric values exactly, including distinct JSON spellings of the same number.
func equalScalar(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	if len(b) == 0 {
		return false
	}
	if a[0] == '"' && b[0] == '"' {
		var x, y string
		return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && x == y
	}
	x, ok := new(big.Rat).SetString(string(a))
	if !ok {
		return false
	}
	y, ok := new(big.Rat).SetString(string(b))
	return ok && x.Cmp(y) == 0
}
