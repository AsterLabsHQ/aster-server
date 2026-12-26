package agenttools

import (
	"encoding/json"
	"testing"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestRecordOutput(t *testing.T) {
	item := workitemmodel.Record{
		ID: "item", WorkItemRevision: "agent", Values: map[string]json.RawMessage{"score": json.RawMessage("3")},
	}
	fields := make([]workitemmodel.RecordFormField, 2)
	fields[0].ID, fields[0].Kind = "score", "number"
	fields[1].ID, fields[1].Kind = "files", attachmentsField
	got := recordOutput("project", item, fields, []workitemmodel.RecordComment{
		{ID: "root", Deleted: true},
		{ID: "comment", ParentCommentID: "root", Body: "body"},
	}, true)
	if got.ProjectID != "project" || got.ID != "item" || got.Revision != "agent" || len(got.Fields) != 2 ||
		string(got.Fields[0].Value) != "3" || got.Fields[0].ReadOnly || !got.Fields[1].ReadOnly ||
		len(got.Comments) != 1 || got.Comments[0].ID != "comment" || !got.MoreComments {
		t.Fatalf("record output: %+v", got)
	}
}
