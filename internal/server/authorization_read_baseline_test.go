package server_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	queryworkitem "github.com/AsterLabsHQ/aster-server/internal/data/query/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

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

// Exercise the production read operations to preserve the number of SQL statements and
// inspect the planner's actual row access paths with their production bind values.
func TestAuthorizationReadBaselineOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	tracer := &pgfixture.QueryTrace{}
	db := pgfixture.OpenWithTracer(t, ctx, tracer)
	actor := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	subject := identityTestSubject(t, actor)
	workItems := newWorkItemTestService(db)
	tx := platformdb.NewTxManager(db)
	planning := datafixture.NewPlanningService(tx, nil)
	planning.BindWorkItemWriter(workItems.Writer())
	query := queryworkitem.NewService(tx)
	caller := workitemquery.MemberCaller(subject)
	project := schema.DemoProjectID
	page, err := query.QueryRecords(ctx, caller, project, workitemquery.RecordQueryInput{Limit: 1, Sort: "created_asc"})
	must(t, err)
	if len(page.Items) == 0 {
		t.Fatal("the seed has no root work item")
	}
	record := page.Items[0]
	definitions := newDefinitionTestService(db, nil)
	definitionActor := definitionActorForAPITest(t, actor)
	space, err := definitions.CreateSpace(ctx, definitionActor, "Authorization probe")
	must(t, err)
	other, err := createDefinedProject(ctx, definitions, definitionActor,
		configmodel.CreateProjectInput{Name: "Authorization probe", SpaceID: space.ID},
		configmodel.ProjectDefinition{Types: []configmodel.ProjectWorkItemType{{ID: "probe", Key: "probe", Name: "Probe"}}})
	must(t, err)
	_, err = createAPITestRecord(t, workItems, ctx, actor, other.ID, workitemmodel.CreateWorkItemInput{TypeID: "probe", Title: "Second source"}, "")
	must(t, err)

	for _, scenario := range []struct {
		name     string
		tableSQL string
		query    func() error
	}{
		{"workspace", "", func() error {
			_, err := workItems.Workspace(ctx, workitemmodel.Actor{Subject: subject}, project)
			return err
		}},
		{"detail", "", func() error {
			_, err := workItems.Record(ctx, workitemmodel.Actor{Subject: subject}, project, record.ID)
			return err
		}},
		{"list", "WITH selected AS MATERIALIZED", func() error {
			_, err := query.QueryRecords(ctx, caller, project, workitemquery.RecordQueryInput{Limit: 10})
			return err
		}},
		{"plan", "WITH RECURSIVE plan_tree", func() error {
			_, err := planning.RecordPlanWithOptions(ctx, planningmodel.Actor{Subject: subject}, project, record.ID, planningmodel.RecordPlanOptions{CriticalPath: true})
			return err
		}},
		{"multi_source", "SELECT r.id, r.created_at FROM records r WHERE ", func() error {
			_, err := query.QueryRecordsAcrossProjects(ctx, caller, workitemquery.CrossProjectRecordQueryInput{Limit: 10, Projects: []workitemquery.CrossRecordProjectQuery{
				{ProjectID: project}, {ProjectID: other.ID},
			}})
			return err
		}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			statements, err := tracer.Capture(scenario.query)
			must(t, err)
			reads, transaction := 0, 0
			planned := 0
			for _, statement := range statements {
				sql := strings.TrimSpace(statement.SQL)
				if scenario.name == "workspace" {
					normalized := " " + strings.Join(strings.Fields(strings.ToLower(sql)), " ") + " "
					for _, relation := range []string{"records", "record_links"} {
						if strings.Contains(normalized, " from "+relation+" ") || strings.Contains(normalized, " join "+relation+" ") {
							t.Fatalf("workspace bootstrap queried %s: %s", relation, sql)
						}
					}
				}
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
				must(t, db.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) "+sql, statement.Args...).Scan(&raw))
				var decoded []struct {
					Plan authorizationReadPlan
				}
				must(t, json.Unmarshal(raw, &decoded))
				if len(decoded) != 1 || decoded[0].Plan.Type == "" {
					t.Fatal("cannot decode the query execution plan")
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
