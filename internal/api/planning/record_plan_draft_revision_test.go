package planning

import (
	"strings"
	"testing"
)

func TestPlanDraftRevisionTransportRequiresOpaqueToken(t *testing.T) {
	valid := strings.Repeat("a1", 32)
	if _, err := recordPlanDraftJSON([]byte(`{"revision":"` + valid + `"}`)); err != nil {
		t.Fatalf("canonical draft revision rejected: %v", err)
	}
	for _, body := range []string{
		`{}`,
		`{"revision":0}`,
		`{"revision":null}`,
		`{"revision":""}`,
		`{"revision":"` + valid[1:] + `"}`,
		`{"revision":"` + valid + `1"}`,
		`{"revision":"` + strings.ToUpper(valid) + `"}`,
		`{"revision":"g` + valid[1:] + `"}`,
	} {
		if _, err := recordPlanDraftJSON([]byte(body)); err == nil {
			t.Errorf("malformed draft revision accepted: %s", body)
		}
	}
}
