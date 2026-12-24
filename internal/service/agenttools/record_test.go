package agenttools

import (
	"encoding/json"
	"slices"
	"testing"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestRunReadsKeepWhatBothMembersSee(t *testing.T) {
	agent := record{
		Revision: "agent", AssigneeIDs: []string{"agent", "hidden"}, Schedule: &workitemmodel.Schedule{},
		Fields: []field{
			{ID: "both", Value: json.RawMessage(`1`)}, {ID: "agent-only", Value: json.RawMessage(`2`)},
			{ID: "locked", Value: json.RawMessage(`3`)}, {ID: "masked", Value: json.RawMessage(`4`)},
		},
		Comments: []comment{{ID: "shown"}, {ID: "private"}},
	}
	human := record{
		Revision: "human", AssigneeIDs: []string{"agent"},
		Fields: []field{
			{ID: "human-only"}, {ID: "masked"}, {ID: "locked", ReadOnly: true, Value: json.RawMessage(`3`)}, {ID: "both", Value: json.RawMessage(`1`)},
		},
		Comments: []comment{{ID: "shown"}, {ID: "newer"}},
	}
	got := agent.sharedWith(human)
	ids := make([]string, 0, len(got.Fields))
	for _, field := range got.Fields {
		ids = append(ids, field.ID)
	}
	if !slices.Equal(ids, []string{"both", "locked", "masked"}) || got.Fields[0].ReadOnly || !got.Fields[1].ReadOnly || got.Fields[2].Value != nil {
		t.Fatalf("fields: %+v", got.Fields)
	}
	if got.Revision != "agent" || !slices.Equal(got.AssigneeIDs, []string{"agent"}) || got.Schedule != nil ||
		len(got.Comments) != 1 || got.Comments[0].ID != "shown" {
		t.Fatalf("shared record: %+v", got)
	}
	if len(agent.Fields) != 4 || len(agent.Comments) != 2 {
		t.Fatal("the first reader's record was changed")
	}
}
