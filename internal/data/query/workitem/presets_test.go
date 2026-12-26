package workitem

import (
	"errors"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func TestRecordPresetPaginationCursor(t *testing.T) {
	member := func(tenantID, memberID string) workitemmodel.Actor {
		t.Helper()
		subject, err := authz.NewMemberSubject(tenantID, memberID)
		if err != nil {
			t.Fatal(err)
		}
		return workitemmodel.Actor{Subject: subject}
	}
	actor := member("tenant-a", "member-a")
	const presetID = "019b76da-a800-7afb-8cc7-19e3a0ae7731"
	query := workitemquery.RecordPresetListQuery{TypeID: "story"}
	limit, first, err := parseRecordPresetPagination(query, actor, "proj-1")
	if err != nil || limit != 50 || first.Scope == "" || first.ID != "" {
		t.Fatalf("initial pagination = (%d, %+v, %v)", limit, first, err)
	}
	query.Limit = 20
	for _, key := range []string{"release bug", strings.Repeat("预", 100), strings.Repeat("<", 100)} {
		query.Cursor, err = encodeRecordPresetCursor(first.Scope, key, presetID)
		if err != nil {
			t.Fatal(err)
		}
		limit, decoded, err := parseRecordPresetPagination(query, actor, "proj-1")
		if err != nil || limit != 20 || decoded.ID != presetID || decoded.SortKey != key {
			t.Fatalf("decoded pagination = (%d, %+v, %v)", limit, decoded, err)
		}
	}
	reject := func(input workitemquery.RecordPresetListQuery, reader workitemmodel.Actor, project, code string) {
		t.Helper()
		if _, _, err := parseRecordPresetPagination(input, reader, project); !errs.HasCode(err, code) {
			t.Fatalf("pagination error = %v, want %s", err, code)
		}
	}
	reject(query, member("tenant-b", "member-a"), "proj-1", "invalid_cursor")
	reject(query, member("tenant-a", "member-b"), "proj-1", "invalid_cursor")
	reject(query, actor, "proj-2", "invalid_cursor")
	reject(workitemquery.RecordPresetListQuery{TypeID: "bug", Cursor: query.Cursor}, actor, "proj-1", "invalid_cursor")
	reject(workitemquery.RecordPresetListQuery{TypeID: "bad id"}, actor, "proj-1", "invalid_identifier")
	reject(workitemquery.RecordPresetListQuery{Limit: 101}, actor, "proj-1", "invalid_limit")
	for _, token := range []string{"not-valid-base64!", strings.Repeat("a", workitemquery.MaxRecordPresetCursorBytes+1), query.Cursor + "\n"} {
		reject(workitemquery.RecordPresetListQuery{TypeID: "story", Cursor: token}, actor, "proj-1", "invalid_cursor")
	}
	for _, key := range []string{"", "a\x00b"} {
		query.Cursor, err = encodeRecordPresetCursor(first.Scope, key, presetID)
		if err != nil {
			t.Fatal(err)
		}
		reject(query, actor, "proj-1", "invalid_cursor")
	}
}

func TestRecordPresetReadAuthorization(t *testing.T) {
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
	reader := NewProjectReader(nil, nil, nil, nil, nil)
	for _, subject := range []authz.Subject{app, delegated, run} {
		actor := workitemmodel.Actor{Subject: subject}
		_, err = reader.ListRecordPresets(t.Context(), actor, "project", workitemquery.RecordPresetListQuery{Limit: -1})
		if !errs.HasCode(err, "application_operation_forbidden") {
			t.Fatalf("list as %v = %v", subject.Kind(), err)
		}
		_, err = reader.GetRecordPreset(t.Context(), actor, "project", "bad-id")
		if !errs.HasCode(err, "application_operation_forbidden") {
			t.Fatalf("read as %v = %v", subject.Kind(), err)
		}
	}
	actor := workitemmodel.Actor{Subject: member}
	_, err = reader.ListRecordPresets(t.Context(), actor, "project", workitemquery.RecordPresetListQuery{})
	if !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("list transaction error = %v", err)
	}
	_, err = reader.GetRecordPreset(t.Context(), actor, "project", "019b76da-a800-7afb-8cc7-19e3a0ae7731")
	if !errors.Is(err, platformdb.ErrNilDB) {
		t.Fatalf("read transaction error = %v", err)
	}
}
