package automation

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
)

func TestAuthoringSetAssignees(t *testing.T) {
	v := AuthoringValidation{ValidateObjectProperties: func(raw []byte, allowed ...string) error {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return err
		}
		for name, value := range fields {
			if !slices.Contains(allowed, name) || string(value) == "null" {
				return errors.New("invalid property")
			}
		}
		return nil
	}}
	for _, raw := range []string{
		`{"kind":"set_assignees","assignees":{"kind":"creator","mode":"replace"}}`,
		`{"kind":"set_assignees","assignees":{"kind":"members","memberIds":["a","b"],"mode":"add","onlyIfUnassigned":false}}`,
		`{"kind":"set_assignees","assignees":{"kind":"role","roleId":"qa","mode":"replace","onlyIfUnassigned":true}}`,
	} {
		for _, template := range []bool{false, true} {
			if err := v.action([]byte(raw), nil, template, false); err != nil {
				t.Fatalf("template=%t, %s: %v", template, raw, err)
			}
		}
		if err := v.action([]byte(raw), nil, false, true); err == nil {
			t.Fatalf("allowed assignment on a metric digest: %s", raw)
		}
	}
	for _, raw := range []string{
		`{"kind":"set_assignees"}`,
		`{"kind":"set_assignees","assignees":{"kind":"creator","mode":"replace"},"typeId":""}`,
		`{"kind":"set_assignees","assignees":{"kind":"members","mode":"add","memberIds":["a"],"roleId":""}}`,
		`{"kind":"set_assignees","assignees":{"kind":"role","roleId":"qa","mode":"add","nodeId":"a"}}`,
		`{"kind":"set_assignees","assignees":{"kind":"creator","mode":"add","onlyIfUnassigned":null}}`,
		`{"kind":"set_assignees","assignees":{"kind":"creator","mode":"add","onlyIfUnassigned":"false"}}`,
		`{"kind":"set_fields","assignees":{"kind":"creator","mode":"add"}}`,
	} {
		if err := v.action([]byte(raw), nil, false, false); err == nil {
			t.Fatalf("accepted invalid action: %s", raw)
		}
	}
}
