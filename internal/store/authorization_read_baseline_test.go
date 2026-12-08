package store_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemqueryfixture"
)

type authorizationReadStatement struct {
	sql  string
	args []any
}

type authorizationReadTracer struct {
	mu         sync.Mutex
	capturing  bool
	statements []authorizationReadStatement
}

func (trace *authorizationReadTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.capturing {
		trace.statements = append(trace.statements, authorizationReadStatement{query.SQL, slices.Clone(query.Args)})
	}
	return ctx
}

func (*authorizationReadTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *authorizationReadTracer) capture(run func() error) ([]authorizationReadStatement, error) {
	trace.mu.Lock()
	trace.capturing = true
	trace.mu.Unlock()
	err := run()
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.capturing = false
	statements := trace.statements
	trace.statements = nil
	return statements, err
}

type authorizationReadPlan struct {
	Type     string                  `json:"Node Type"`
	Index    string                  `json:"Index Name"`
	Relation string                  `json:"Relation Name"`
	Plans    []authorizationReadPlan `json:"Plans"`
}

func (plan authorizationReadPlan) summarize(parts *[]string) {
	description := plan.Type
	if plan.Index != "" {
		description += "(" + plan.Index + ")"
	} else if plan.Relation != "" {
		description += "(" + plan.Relation + ")"
	}
	if !slices.Contains(*parts, description) {
		*parts = append(*parts, description)
	}
	for _, child := range plan.Plans {
		child.summarize(parts)
	}
}

// Exercise the real store methods to preserve the number of SQL statements and
// inspect the planner's actual row access paths with their production bind values.
func TestAuthorizationReadBaselineOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	tracer := &authorizationReadTracer{}
	db := openProjectModelTestDBWithTracer(t, ctx, tracer)
	repo := store.New(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project := store.DemoProjectID
	workspace, err := readWorkItemWorkspace(repo, ctx, actor, project)
	must(t, err)
	if len(workspace.Records) == 0 {
		t.Fatal("the seed has no root work item")
	}
	record := workspace.Records[0]
	other, err := createProjectInOwnSpace(repo, ctx, actor, store.CreateProjectInput{Name: "Authorization probe"})
	must(t, err)
	_, err = publishProjectDefinition(ctx, repo, actor, other.ID, store.ProjectDefinition{
		Types: []store.ProjectWorkItemType{{ID: "probe", Key: "probe", Name: "Probe"}},
	})
	must(t, err)
	_, err = createRecordForTest(repo, ctx, actor, other.ID, store.CreateRecordInput{TypeID: "probe", Title: "Second source"}, "")
	must(t, err)

	for _, scenario := range []struct {
		name     string
		tableSQL string
		query    func() error
	}{
		{"detail", "", func() error {
			_, err := readWorkItemRecord(repo, ctx, actor, project, record.ID)
			return err
		}},
		{"list", "WITH selected AS MATERIALIZED", func() error {
			_, err := queryRecords(repo, ctx, actor, project, store.RecordQueryInput{Limit: 10})
			return err
		}},
		{"plan", "WITH RECURSIVE plan_tree", func() error {
			_, err := store.PlanningForTest(repo).RecordPlanWithOptions(ctx, actor, project, record.ID, store.RecordPlanOptions{CriticalPath: true})
			return err
		}},
		{"multi_source", "SELECT r.id, r.created_at FROM records r WHERE ", func() error {
			_, err := queryRecordsAcrossProjects(repo, ctx, actor, workitemqueryfixture.CrossProjectRecordQueryInput{Limit: 10, Projects: []workitemqueryfixture.CrossRecordProjectQuery{
				{ProjectID: project}, {ProjectID: other.ID},
			}})
			return err
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			statements, err := tracer.capture(scenario.query)
			must(t, err)
			reads, transaction := 0, 0
			planned := 0
			for _, statement := range statements {
				sql := strings.TrimSpace(statement.sql)
				switch {
				case strings.HasPrefix(sql, "SELECT"), strings.HasPrefix(sql, "WITH"):
					reads++
				case strings.HasPrefix(sql, "begin"), strings.HasPrefix(sql, "commit"), strings.HasPrefix(sql, "rollback"):
					transaction++
				}
				if scenario.tableSQL == "" || !strings.Contains(sql, scenario.tableSQL) {
					continue
				}
				var raw []byte
				must(t, db.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) "+sql, statement.args...).Scan(&raw))
				var decoded []struct {
					Plan authorizationReadPlan
				}
				must(t, json.Unmarshal(raw, &decoded))
				if len(decoded) != 1 || decoded[0].Plan.Type == "" {
					t.Fatal("cannot decode the store query execution plan")
				}
				var parts []string
				decoded[0].Plan.summarize(&parts)
				t.Logf("plan=%s", strings.Join(parts, ", "))
				planned++
			}
			if reads == 0 || scenario.tableSQL != "" && planned == 0 {
				t.Fatalf("incomplete trace: reads=%d plans=%d", reads, planned)
			}
			t.Logf("statements=%d data_reads=%d transaction_statements=%d", len(statements), reads, transaction)
		})
	}
}
