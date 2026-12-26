package workitem

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestDelegatedReadBoundary(t *testing.T) {
	agent, _ := authz.NewMemberSubject("tenant", "agent")
	human, _ := authz.NewMemberSubject("tenant", "human")
	subject, _ := authz.NewAgentDelegatedSubject(agent, human, "project", "run", 1)
	caller := workitemquery.DelegatedCaller{RunScope: agentbiz.RunScope{Subject: subject, Tools: []string{agentbiz.ToolReadRecord}}}
	tx := new(sql.Tx)
	executor, represented, err := delegatedMembers(tx, caller, agentbiz.ToolReadRecord, "agent_run.record_read")
	if err != nil || executor != agent || represented != human {
		t.Fatalf("unexpected readers: %+v, %+v, %v", executor, represented, err)
	}
	if _, _, err := delegatedMembers(tx, caller, agentbiz.ToolSearchRecords, "agent_run.record_search"); !errs.HasCode(err, "agent_tool_forbidden") {
		t.Fatalf("search without a tool grant: %v", err)
	}
	caller.Subject = agent
	if _, _, err := delegatedMembers(tx, caller, agentbiz.ToolReadRecord, "agent_run.record_read"); !errors.Is(err, authz.ErrInvalidContext) {
		t.Fatalf("member accepted as a run: %v", err)
	}
}

func TestDelegatedSearchScope(t *testing.T) {
	member := func(id string) authz.Subject {
		subject, _ := authz.NewMemberSubject("tenant", id)
		return subject
	}
	scope := func(agent, human, run string, attempt int) string {
		subject, err := authz.NewAgentDelegatedSubject(member(agent), member(human), "project", run, attempt)
		if err != nil {
			t.Fatal(err)
		}
		key, err := delegatedSearchScope(subject, "query", "")
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	original := scope("agent", "human", "run", 1)
	for _, other := range []string{
		scope("other", "human", "run", 1), scope("agent", "other", "run", 1),
		scope("agent", "human", "other", 1), scope("agent", "human", "run", 2),
	} {
		if other == original {
			t.Fatal("cursor scope did not change with the delegation")
		}
	}
}

func TestSharedDetail(t *testing.T) {
	agent := workitemmodel.Record{
		WorkItemRevision: "agent", AssigneeIDs: []string{"agent", "hidden"}, Schedule: &workitemmodel.Schedule{},
		Values: map[string]json.RawMessage{
			"both": json.RawMessage("1"), "private": json.RawMessage("2"), "locked": json.RawMessage("3"),
			"masked": json.RawMessage("4"), "rollup": json.RawMessage("5"),
		},
	}
	human := workitemmodel.Record{
		WorkItemRevision: "human", AssigneeIDs: []string{"agent"},
		Values: map[string]json.RawMessage{"both": json.RawMessage("1"), "locked": json.RawMessage("3"), "rollup": json.RawMessage("2")},
	}
	fields := func(ids ...string) []workitemmodel.RecordFormField {
		out := make([]workitemmodel.RecordFormField, len(ids))
		for i, id := range ids {
			out[i].ID = id
		}
		return out
	}
	mine := fields("both", "private", "locked", "masked", "rollup")
	theirs := fields("human-only", "masked", "locked", "both", "rollup")
	theirs[2].ReadOnly = true
	got := sharedDetail(agent, mine, human, theirs)
	var ids []string
	for _, field := range got.Fields {
		ids = append(ids, field.ID)
	}
	if !slices.Equal(ids, []string{"both", "locked", "masked", "rollup"}) || got.Fields[0].ReadOnly || !got.Fields[1].ReadOnly {
		t.Fatalf("fields: %+v", got.Fields)
	}
	if len(got.Item.Values) != 2 || string(got.Item.Values["locked"]) != "3" || string(got.Item.Values["both"]) != "1" ||
		got.Item.WorkItemRevision != "agent" || !slices.Equal(got.Item.AssigneeIDs, []string{"agent"}) || got.Item.Schedule != nil {
		t.Fatalf("shared record: %+v", got.Item)
	}
	if mine[2].ReadOnly || len(agent.Values) != 5 || len(agent.AssigneeIDs) != 2 {
		t.Fatal("changed the agent's projection")
	}
}

func TestSharedDetailChecksBothFormConditions(t *testing.T) {
	item := workitemmodel.Record{Values: map[string]json.RawMessage{
		"locked": json.RawMessage("true"), "notes": json.RawMessage(`"kept"`),
	}}
	condition := &configmodel.ProjectFormCondition{FieldID: "locked", Equals: json.RawMessage("true")}
	mine := []workitemmodel.RecordFormField{{Field: configmodel.Field{ID: "notes"}, VisibleWhen: condition}}
	theirs := []workitemmodel.RecordFormField{{Field: configmodel.Field{ID: "notes"}, ReadOnlyWhen: condition}}
	for _, flag := range []string{"true", "false"} {
		item.Values["locked"] = json.RawMessage(flag)
		got := sharedDetail(item, mine, item, theirs)
		if len(got.Fields) != 1 || !got.Fields[0].ReadOnly || len(got.Item.Values) != 1 || string(got.Item.Values["notes"]) != `"kept"` {
			t.Fatalf("off-form controller %s: %+v", flag, got)
		}
	}
}
