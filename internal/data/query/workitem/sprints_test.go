package workitem

import (
	"errors"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func TestSprintReportReadAuthorization(t *testing.T) {
	member, err := authz.NewMemberSubject("tenant", "reader")
	if err != nil {
		t.Fatal(err)
	}
	app, err := authz.NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := authz.NewDelegatedSubject(app, member)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := authz.NewMemberSubject("tenant", "agent")
	if err != nil {
		t.Fatal(err)
	}
	run, err := authz.NewAgentDelegatedSubject(agent, member, "project", "run", 1)
	if err != nil {
		t.Fatal(err)
	}
	const id = "0190a5b0-7e1c-7c55-8b43-0f6a3c1d2e4a"
	reader := NewProjectReader(nil, nil, nil, nil, nil)
	for _, include := range []bool{false, true} {
		input := workitemquery.SprintReportQuery{IncludeDailyTrend: include}
		for _, subject := range []authz.Subject{app, delegated, run} {
			_, err := reader.GetSprintReport(t.Context(), workitemmodel.Actor{Subject: subject}, "project", id, input)
			if !errs.HasCode(err, "application_operation_forbidden") {
				t.Fatalf("report as %v = %v", subject.Kind(), err)
			}
		}
		report, err := reader.GetSprintReport(t.Context(), workitemmodel.Actor{Subject: member}, "project", id, input)
		if !errors.Is(err, platformdb.ErrNilDB) || report.SprintTrend != nil {
			t.Fatalf("failed read returned %+v, %v", report, err)
		}
	}
}

func TestSprintListPagination(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant", "reader")
	if err != nil {
		t.Fatal(err)
	}
	actor := workitemmodel.Actor{Subject: subject}
	query := workitemquery.ProjectSprintQuery{TypeID: "iteration"}
	limit, start, err := parseSprintListPagination(query, actor, "project")
	if err != nil || limit != 50 || start.Scope == "" {
		t.Fatalf("first page = %d, %+v, %v", limit, start, err)
	}
	const id = "0190a5b0-7e1c-7c55-8b43-0f6a3c1d2e4a"
	completed := time.Date(2026, 6, 3, 0, 0, 0, 0, time.UTC)
	for rank, state := range []string{"active", "planned", "completed"} {
		item := workitemquery.SprintSummary{ID: id, State: state, StartDate: "2026-05-01", CompletedAt: &completed}
		query.Cursor, err = encodeSprintListCursor(start.Scope, item)
		if err != nil {
			t.Fatal(err)
		}
		query.Limit = 10
		limit, pos, err := parseSprintListPagination(query, actor, "project")
		if err != nil || limit != 10 || pos.ID != id || pos.StateRank != rank {
			t.Fatalf("%s cursor = %+v, %v", state, pos, err)
		}
		if state == "completed" {
			if pos.StartDate != "" || pos.CompletedAt == nil || !pos.CompletedAt.Equal(completed) {
				t.Fatalf("completion key = %+v", pos)
			}
		} else if pos.StartDate != item.StartDate || pos.CompletedAt != nil {
			t.Fatalf("start key = %+v", pos)
		}
		if _, _, err := parseSprintListPagination(query, actor, "other"); !errs.HasCode(err, "invalid_cursor") {
			t.Fatalf("cross-project cursor error = %v", err)
		}
	}
	query.State = "active"
	if _, _, err := parseSprintListPagination(query, actor, "project"); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("changed state filter error = %v", err)
	}
}
