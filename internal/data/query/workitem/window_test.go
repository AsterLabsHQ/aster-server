package workitem_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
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
	reader := queryworkitem.NewService(nil, nil)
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
	input.Windows = []workitemquery.RecordGroupWindow{{StatusID: "open", Limit: 51}}
	requireErrStatusCode(t, group(member), http.StatusBadRequest, "invalid_record_group")
}

func TestBoardStatementCount(t *testing.T) {
	ctx := t.Context()
	trace := &pgfixture.QueryTrace{}
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	w := seedWorld(t, ctx, db, "board", false)
	reader := workitemqueryfixture.New(db)
	member, err := authz.NewMemberSubject(w.tenantID, w.readerID)
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, ctx, db, `UPDATE project_members SET role='editor'
		WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`, w.tenantID, w.projA, w.readerID)
	execSQL(t, ctx, db, `INSERT INTO tenant_members (tenant_id,id,kind,name)
		SELECT $1, 'lane'||n, 'agent', 'Lane '||n FROM generate_series(0,3) n`, w.tenantID)
	execSQL(t, ctx, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role)
		SELECT $1,$2,'lane'||n,'editor' FROM generate_series(0,3) n`, w.tenantID, w.projA)
	execSQL(t, ctx, db, `INSERT INTO project_record_flows (tenant_id,project_id,config_revision,type_id,flow_key,snapshot)
		SELECT $1,$2,1,'type-task','board',jsonb_build_object(
			'statuses',jsonb_agg(jsonb_build_object('id','s'||n,'name','Stage '||n,'category','todo')) ||
				'[{"id":"done","name":"Done","category":"done"}]'::jsonb,
			'transitions',jsonb_agg(jsonb_build_object('from','s'||n,'to','done')))
		FROM generate_series(0,4) n`, w.tenantID, w.projA)
	execSQL(t, ctx, db, `WITH cards AS (
			INSERT INTO records (tenant_id,project_id,id,type_id,title,status,attributes,created_by_member_id,config_revision,flow_key)
			SELECT $1,$2,('01950001-0000-7000-8000-'||lpad(n::text,12,'0'))::uuid,'type-task','Card '||n,
				's'||((n/4)%5),jsonb_build_object('f_score', n,'f_secret','private'),$3,1,'board'
			FROM generate_series(0,199) n RETURNING *
		) INSERT INTO record_assignees (tenant_id,project_id,record_id,member_id)
		SELECT tenant_id,project_id,id,'lane'||((attributes->>'f_score')::int%4) FROM cards`,
		w.tenantID, w.projA, w.adminID)
	input := workitemquery.RecordGroupInput{
		GroupBy: workitemquery.RecordGroupBy{Property: "status"}, SwimlaneBy: &workitemquery.RecordGroupBy{Property: "assignee"},
		FieldIDs: &[]string{"f_score", "f_double", "f_secret"},
	}
	for i := range 20 {
		lane := fmt.Sprintf("lane%d", i%4)
		input.Windows = append(input.Windows, workitemquery.RecordGroupWindow{StatusID: fmt.Sprintf("s%d", i/4), LaneKey: &lane, Limit: 10})
	}
	read := func(windows []workitemquery.RecordGroupWindow, distinct int) int {
		t.Helper()
		in := input
		in.Windows = windows
		var board workitemquery.RecordGroupResult
		statements, err := trace.Capture(func() error {
			var err error
			board, err = reader.GroupRecords(ctx, workitemquery.MemberCaller(member), w.projA, in)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(board.Windows) != len(windows) {
			t.Fatalf("got %d windows, want %d", len(board.Windows), len(windows))
		}
		seen := map[string]bool{}
		for i, page := range board.Windows {
			want := windows[i]
			if page.StatusID != want.StatusID || page.LaneKey == nil || *page.LaneKey != *want.LaneKey ||
				page.Count != 10 || len(page.Items) != want.Limit {
				t.Fatalf("window %d returned %d of %d", i, len(page.Items), page.Count)
			}
			for _, card := range page.Items {
				r := card.Record
				if r.Status != want.StatusID || !slices.Contains(r.AssigneeIDs, *want.LaneKey) || len(r.Values) != 2 ||
					r.Values["f_secret"] != nil || card.Capabilities.ID != r.ID || slices.Contains(card.Capabilities.WritableFieldIDs, "f_secret") ||
					card.TransitionTargets.ID != r.ID || len(card.TransitionTargets.Targets) != 1 || card.TransitionTargets.Targets[0].Status != "done" {
					t.Fatalf("incorrect card projection for %s, targets %v", r.ID, card.TransitionTargets)
				}
				seen[r.ID] = true
			}
		}
		// The driver puts its result formats before the arguments.
		groupReads, projections, actionReads := 0, 0, 0
		for _, stmt := range statements {
			if strings.Contains(stmt.SQL, "board_items AS MATERIALIZED") {
				groupReads++
			}
			if strings.Contains(stmt.SQL, "COALESCE(t.owner_id::text, '')") && strings.Contains(stmt.SQL, "r.id = ANY($3::uuid[])") {
				actionReads++
				ids, ok := stmt.Args[3].([]string)
				if !ok || len(ids) != distinct {
					t.Fatalf("loaded actions for %d ids (%T), want %d", len(ids), stmt.Args[3], distinct)
				}
			}
			if strings.Contains(stmt.SQL, "r.number_series_id, r.record_number, r.flow_key, r.flow_config_revision") && strings.Contains(stmt.SQL, "r.id = ANY($5::uuid[])") {
				projections++
				ids, ok := stmt.Args[5].([]string)
				if !ok || len(ids) != distinct {
					t.Fatalf("projected %d ids (%T), want %d", len(ids), stmt.Args[5], distinct)
				}
			}
		}
		if groupReads != 1 || projections != 1 || actionReads != 1 || len(seen) != distinct {
			t.Fatalf("saw %d group reads, %d projections, %d action reads, %d different cards", groupReads, projections, actionReads, len(seen))
		}
		t.Logf("%d windows, %d distinct records: %d statements including transaction control", len(windows), distinct, len(statements))
		return len(statements)
	}
	one := input.Windows[0]
	one.Limit = 1
	small := read([]workitemquery.RecordGroupWindow{one}, 1)
	if ten, all := read(input.Windows[:1], 10), read(input.Windows, 200); small != ten || small != all {
		t.Errorf("statement count grew from %d to %d to %d", small, ten, all)
	}
	// Changing the number of candidates for a formula sort must not add
	// separate operand queries for extra pages of candidates.
	input.Query = &workitemquery.RecordQueryInput{
		TypeIDs: []string{"type-task"}, StatusIDs: []string{"s0"},
		FormulaSort: &workitemquery.RecordFormulaSort{FieldID: "f_double", Direction: "desc"},
	}
	short := read([]workitemquery.RecordGroupWindow{one}, 1)
	input.Query.StatusIDs = []string{"s0", "s1", "s2", "s3", "s4"}
	if full := read(input.Windows, 200); short != full {
		t.Errorf("formula sort grew from %d to %d statements", short, full)
	}
	input.Query = nil
	// Both lanes now contain the same ten records.
	execSQL(t, ctx, db, `DELETE FROM record_assignees a USING records r WHERE
		(a.tenant_id,a.project_id,a.record_id)=(r.tenant_id,r.project_id,r.id)
		AND (r.tenant_id,r.project_id,r.status,a.member_id)=($1,$2,'s0','lane1')`, w.tenantID, w.projA)
	execSQL(t, ctx, db, `INSERT INTO record_assignees (tenant_id,project_id,record_id,member_id)
		SELECT tenant_id,project_id,id,'lane1' FROM records
		WHERE (tenant_id,project_id,status)=($1,$2,'s0') AND (attributes->>'f_score')::int%4=0`, w.tenantID, w.projA)
	if shared := read(input.Windows[:2], 10); shared != small {
		t.Errorf("shared records needed %d statements, want %d", shared, small)
	}
}

type boardChangeKey struct{}

type boardChangeTracer struct{ pgfixture.QueryTrace }

func (trace *boardChangeTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if change, ok := ctx.Value(boardChangeKey{}).(func()); ok && strings.Contains(data.SQL, "SELECT DISTINCT ON (r.status)") {
		change()
	}
	return trace.QueryTrace.TraceQueryStart(ctx, conn, data)
}

func TestBoardSnapshot(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.OpenWithTracer(t, ctx, &boardChangeTracer{})
	db.SetMaxOpenConns(4)
	w := seedWorld(t, ctx, db, "snapshot", true)
	reader := workitemqueryfixture.New(db)
	member, err := authz.NewMemberSubject(w.tenantID, w.readerID)
	if err != nil {
		t.Fatal(err)
	}
	// Commit on a second connection between finding the windows and loading the cards.
	changed := false
	during := context.WithValue(ctx, boardChangeKey{}, func() {
		execSQL(t, ctx, db, `UPDATE records SET archived_at=now(),title='Archived',attributes='{}'
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, w.tenantID, w.projA, w.recA2)
		execSQL(t, ctx, db, `UPDATE project_members SET role='editor'
			WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`, w.tenantID, w.projA, w.readerID)
		changed = true
	})
	in := workitemquery.RecordGroupInput{GroupBy: workitemquery.RecordGroupBy{Property: "status"},
		Windows: []workitemquery.RecordGroupWindow{{StatusID: "open", Limit: 10}}}
	board, err := reader.GroupRecords(during, workitemquery.MemberCaller(member), w.projA, in)
	if err != nil || !changed || board.Total != 3 || len(board.Windows) != 1 || board.Windows[0].Count != 2 || len(board.Windows[0].Items) != 2 {
		t.Fatalf("in-flight read changed=%t total=%d: %v", changed, board.Total, err)
	}
	card := board.Windows[0].Items[0]
	if card.Record.ID != w.recA2 || card.Record.Title != "Beta Task" || string(card.Record.Values["f_score"]) != "10" ||
		card.Record.Values["f_secret"] != nil || card.Record.CanEdit || len(card.Capabilities.WritableFieldIDs) != 0 ||
		card.TransitionTargets.Code != "project_read_only" || card.TransitionTargets.BatchAllowed ||
		card.TransitionTargets.Targets == nil || len(card.TransitionTargets.Targets)+len(card.TransitionTargets.NodeTargets) != 0 {
		t.Fatalf("mixed snapshots for %s", card.Record.ID)
	}
	board, err = reader.GroupRecords(ctx, workitemquery.MemberCaller(member), w.projA, in)
	if err != nil || board.Total != 2 || len(board.Windows) != 1 || board.Windows[0].Count != 1 || len(board.Windows[0].Items) != 1 ||
		board.Windows[0].Items[0].Record.ID != w.recA1 || !board.Windows[0].Items[0].Record.CanEdit {
		t.Fatalf("new read failed to see the committed changes, total=%d: %v", board.Total, err)
	}
	page, err := reader.QueryRecords(ctx, workitemquery.MemberCaller(member), w.projA, workitemquery.RecordQueryInput{StatusIDs: []string{"open"}, IncludeTotal: true})
	if err != nil || page.Total == nil || *page.Total != board.Windows[0].Count || len(page.Items) != 1 ||
		page.Items[0].WorkItemRevision != board.Windows[0].Items[0].Record.WorkItemRevision {
		t.Fatalf("visible revisions or counts disagree after archive: %v", err)
	}
}
