package workitem_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
)

func TestGroupRecordsBeforeRead(t *testing.T) {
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
	reader := queryworkitem.NewService(nil)
	input := workitemquery.RecordGroupInput{
		GroupBy:    workitemquery.RecordGroupBy{Property: "type"},
		SwimlaneBy: &workitemquery.RecordGroupBy{Property: "assignee"},
	}
	group := func(subject authz.Subject) error {
		_, err := reader.GroupRecords(t.Context(), workitemquery.Caller{Subject: subject}, "project", input)
		return err
	}
	for _, caller := range []authz.Subject{app, delegated} {
		requireErrStatusCode(t, group(caller), http.StatusForbidden, "application_operation_forbidden")
	}
	requireErrStatusCode(t, group(run), http.StatusNotFound, "project_not_found")
	requireErrStatusCode(t, group(member), http.StatusBadRequest, "invalid_record_group")
	input.GroupBy.Property = "status"
	if err := group(member); !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("transaction error = %v", err)
	}
}
