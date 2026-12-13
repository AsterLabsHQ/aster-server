package workitem

import (
	"encoding/json"
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestNormalizeCrossSpaceCandidateDraftValuesUnicode(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "unpaired high surrogate", raw: `"\ud800"`},
		{name: "unpaired low surrogate in list", raw: `["ok","\udc00"]`},
		{name: "replacement character", raw: `"\ufffd"`, want: `"�"`},
		{name: "paired UTF-16 escape in list", raw: `["\ud83d\ude00"]`, want: `["😀"]`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			values, ok := workitembiz.NormalizeCrossSpaceCandidateDraftValues(map[string]json.RawMessage{"field": json.RawMessage(test.raw)})
			if ok != (test.want != "") || string(values["field"]) != test.want {
				t.Fatalf("normalize %q got %s, valid=%v, want %q", test.raw, values["field"], ok, test.want)
			}
		})
	}
}
