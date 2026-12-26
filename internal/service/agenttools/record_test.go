package agenttools

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestRecordOutput(t *testing.T) {
	item := workitemmodel.Record{
		ID: "item", WorkItemRevision: "agent", ArchivedAt: new(time.Time), Values: map[string]json.RawMessage{"score": json.RawMessage("3")},
	}
	fields := make([]workitemmodel.RecordFormField, 2)
	fields[0].ID, fields[0].Kind = "score", "number"
	fields[1].ID, fields[1].Kind = "files", attachmentsField
	got := recordOutput("project", item, fields, []workitemmodel.RecordComment{
		{ID: "root", Deleted: true},
		{ID: "comment", ParentCommentID: "root", Body: "body"},
	}, true)
	if got.ProjectID != "project" || got.ID != "item" || got.Revision != "agent" || !got.Archived || len(got.Fields) != 2 ||
		string(got.Fields[0].Value) != "3" || got.Fields[0].ReadOnly || !got.Fields[1].ReadOnly ||
		len(got.Comments) != 1 || got.Comments[0].ID != "comment" || !got.MoreComments {
		t.Fatalf("record output: %+v", got)
	}
}

type recordFormRepo struct{ workitembiz.AgentToolRepo }

func (recordFormRepo) Record(context.Context, workitembiz.Actor, string, string) (workitembiz.Record, error) {
	return workitembiz.Record{Values: map[string]json.RawMessage{"notes": json.RawMessage(`"kept"`)}}, nil
}

func (recordFormRepo) RecordDetailForm(context.Context, workitembiz.Actor, string, string) (workitembiz.RecordForm, error) {
	return workitembiz.RecordForm{
		Fields: []workitemmodel.RecordFormField{{
			Field:        configmodel.Field{ID: "notes", Kind: "text"},
			ReadOnlyWhen: &configmodel.ProjectFormCondition{FieldID: "flag", Equals: json.RawMessage("true")},
		}},
		ConditionValues: map[string]json.RawMessage{"flag": json.RawMessage("true")},
	}, nil
}

func (recordFormRepo) RecordComments(context.Context, workitembiz.Actor, string, string, workitembiz.RecordPageQuery) (workitembiz.RecordCommentPage, error) {
	return workitembiz.RecordCommentPage{}, nil
}

func TestReadRecordFormConditions(t *testing.T) {
	h := Handler{items: recordFormRepo{}}
	got, err := h.readRecord(t.Context(), workitembiz.Actor{}, "project", "item")
	if err != nil || len(got.Fields) != 1 || !got.Fields[0].ReadOnly || string(got.Fields[0].Value) != `"kept"` {
		t.Fatalf("member tool form: %+v, %v", got, err)
	}
}
