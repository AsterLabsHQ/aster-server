package server_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemqueryfixture"
)

func TestCrossProjectRecordQueryScaleOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	trace := &crossProjectScaleTracer{}
	db := pgfixture.OpenWithTracer(t, ctx, trace)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	const projectCount, typesPerProject = 8, 25
	const rankID, summaryID, bodyID = "scale-rank", "scale-summary", "scale-body"
	configuration := configmodel.ProjectDefinition{Revision: 1, Fields: []configmodel.ProjectField{
		{ID: rankID, Key: rankID, Name: "优先级", Kind: "number"},
		{ID: summaryID, Key: summaryID, Name: "摘要", Kind: "text"},
		{ID: bodyID, Key: bodyID, Name: "正文", Kind: "rich_text"},
	}}
	for i := range typesPerProject {
		key := fmt.Sprintf("scale-type-%02d", i)
		configuration.Types = append(configuration.Types, configmodel.ProjectWorkItemType{ID: key, Key: key, Name: fmt.Sprintf("工作项类型 %d", i),
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: rankID}, {FieldID: summaryID}, {FieldID: bodyID}},
		})
	}
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "跨项目查询规模验收")
	must(t, err)
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, configuration)

	type expectedRecord struct {
		id, projectID, typeID string
		createdAt             time.Time
		rank                  *int
		values                map[string]json.RawMessage
		canEdit               bool
	}
	var allProjects, baselineProjects []workitemqueryfixture.CrossRecordProjectQuery
	var allRecords, baselineRecords []expectedRecord
	startingTime := time.Date(2025, time.February, 10, 0, 0, 0, 0, time.UTC)
	for projectIndex := range projectCount {
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: fmt.Sprintf("规模项目 %02d", projectIndex),
			SpaceID: space.ID}, release)
		must(t, err)
		role := "viewer"
		if projectIndex%2 == 0 {
			role = "editor"
		}
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, role)
		must(t, err)
		projectQuery := workitemqueryfixture.CrossRecordProjectQuery{ProjectID: project.ID}
		for typeIndex, kind := range configuration.Types {
			index := projectIndex*typesPerProject + typeIndex
			term := fmt.Sprintf("source-%03d", index)
			summary, err := json.Marshal("摘要 " + term)
			must(t, err)
			body, err := json.Marshal(term + " " + strings.Repeat("核对工作项正文。\n", 1+index%65))
			must(t, err)
			values := map[string]json.RawMessage{summaryID: summary, bodyID: body}
			var rank *int
			if index%11 != 0 {
				value := (index * 17) % 43
				rank = &value
				values[rankID] = json.RawMessage(strconv.Itoa(value))
			}
			record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind.ID, Title: "验收 " + term, Values: values}, "")
			must(t, err)
			createdAt := startingTime.Add(time.Duration(index/3) * time.Second)
			_, err = db.ExecContext(ctx, `UPDATE records SET created_at=$1 WHERE (tenant_id,project_id,id)=($2,$3,$4)`,
				createdAt, admin.TenantID, project.ID, record.ID)
			must(t, err)
			if typeIndex == 0 {
				_, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind.ID, Title: "仅匹配来源 " + term, Values: values}, "")
				must(t, err)
			}
			query := workitemqueryfixture.RecordQueryInput{Search: term}
			projected := values
			switch index % 3 {
			case 1:
				query.FieldIDs = &[]string{}
				projected = map[string]json.RawMessage{}
			case 2:
				query.FieldIDs = &[]string{summaryID}
				projected = map[string]json.RawMessage{summaryID: summary}
			}
			projectQuery.TypeQueries = append(projectQuery.TypeQueries, workitemqueryfixture.CrossProjectRecordTypeQuery{TypeID: kind.ID, Query: query})
			expected := expectedRecord{id: record.ID, projectID: project.ID, typeID: kind.ID, createdAt: createdAt,
				rank: rank, values: projected, canEdit: role == "editor"}
			allRecords = append(allRecords, expected)
			if projectIndex < 2 && typeIndex < 10 {
				baselineRecords = append(baselineRecords, expected)
			}
		}
		allProjects = append(allProjects, projectQuery)
		if projectIndex < 2 {
			projectQuery.TypeQueries = projectQuery.TypeQueries[:10]
			baselineProjects = append(baselineProjects, projectQuery)
		}
	}

	queryInput := func(projects []workitemqueryfixture.CrossRecordProjectQuery, limit int, byRank bool) workitemqueryfixture.CrossProjectRecordQueryInput {
		input := workitemqueryfixture.CrossProjectRecordQueryInput{Projects: slices.Clone(projects), Limit: limit,
			Shared: &workitemqueryfixture.CrossProjectRecordSharedCriteria{Search: "验收"}}
		if byRank {
			const logicalRank = "portable-rank"
			input.Sort = &workitemqueryfixture.CrossProjectRecordSort{FieldKey: logicalRank, FieldKind: "number", Direction: "asc"}
			for i := range input.Projects {
				input.Projects[i].FieldMappings = []workitemqueryfixture.CrossProjectRecordFieldMapping{{FieldKey: logicalRank, ProjectFieldKey: rankID}}
			}
		}
		return input
	}
	for _, scope := range []struct {
		projects []workitemqueryfixture.CrossRecordProjectQuery
		records  []expectedRecord
		limit    int
	}{{baselineProjects, baselineRecords, 7}, {allProjects, allRecords, 73}} {
		for _, byRank := range []bool{false, true} {
			order := "created"
			if byRank {
				order = "rank"
			}
			t.Run(fmt.Sprintf("sources-%d/%s", len(scope.records), order), func(t *testing.T) {
				want := slices.Clone(scope.records)
				slices.SortFunc(want, func(a, b expectedRecord) int {
					if byRank {
						switch {
						case a.rank == nil && b.rank != nil:
							return 1
						case a.rank != nil && b.rank == nil:
							return -1
						case a.rank != nil && b.rank != nil && *a.rank != *b.rank:
							return cmp.Compare(*a.rank, *b.rank)
						}
					}
					return cmp.Or(b.createdAt.Compare(a.createdAt), cmp.Compare(b.id, a.id), cmp.Compare(b.projectID, a.projectID))
				})
				input := queryInput(scope.projects, scope.limit, byRank)
				var revisions []workitemqueryfixture.CrossRecordProjectRevision
				for start := 0; start < len(want); start += scope.limit {
					trace.queries.Store(0)
					started := time.Now()
					page, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), input)
					elapsed := time.Since(started)
					must(t, err)
					end := min(len(want), start+scope.limit)
					t.Logf("page %d: %d rows in %s, %d PostgreSQL statements", start/scope.limit+1, len(page.Items), elapsed, trace.queries.Load())
					if len(page.Items) != end-start || (page.NextCursor != "") != (end < len(want)) || len(page.ProjectRevisions) != len(scope.projects) {
						t.Fatalf("incorrect page at offset %d: rows=%d cursor present=%t projects=%d", start, len(page.Items), page.NextCursor != "", len(page.ProjectRevisions))
					}
					if start == 0 {
						revisions = page.ProjectRevisions
					} else if !slices.Equal(revisions, page.ProjectRevisions) {
						t.Fatalf("project revisions changed across pages: %v -> %v", revisions, page.ProjectRevisions)
					}
					for i, item := range page.Items {
						expected := want[start+i]
						if item.ID != expected.id || item.ProjectID != expected.projectID || item.TypeID != expected.typeID ||
							!item.CreatedAt.Equal(expected.createdAt) || item.CanEdit != expected.canEdit || !reflect.DeepEqual(item.Values, expected.values) {
							t.Fatalf("incorrect order, scope or projection at row %d: got %s/%s/%s, expected %s/%s/%s", start+i,
								item.ProjectID, item.TypeID, item.ID, expected.projectID, expected.typeID, expected.id)
						}
					}
					input.Cursor = page.NextCursor
				}
			})
		}
	}

	tooMany := queryInput(allProjects, 1, false)
	tooMany.Projects[0].TypeQueries = append(slices.Clone(tooMany.Projects[0].TypeQueries), workitemqueryfixture.CrossProjectRecordTypeQuery{TypeID: "extra-type"})
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, member), tooMany)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_project_record_query")

	installation := installViewFixtureApp(t, repo, admin, definitionmodel.Project{ID: allProjects[0].ProjectID}, "规模查询应用", "viewer", []string{openplatformbiz.ApplicationScopeWorkItemsRead})
	for _, project := range allProjects[1:] {
		_, err := repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ProjectID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
		must(t, err)
	}
	app := issueViewFixtureApp(t, repo, installation, nil)
	appInput := queryInput(allProjects, 4, true)
	head, err := repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, app), appInput)
	must(t, err)
	if len(head.Items) != appInput.Limit || head.NextCursor == "" || slices.ContainsFunc(head.Items, func(item workitemqueryfixture.CrossProjectRecordQueryItem) bool { return item.CanEdit }) {
		t.Fatalf("wrong OAuth result at 200 sources: rows=%d cursor present=%t", len(head.Items), head.NextCursor != "")
	}
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, allProjects[len(allProjects)-1].ProjectID))
	appInput.Cursor = head.NextCursor
	_, err = repo.WorkItemQuery.QueryRecordsAcrossProjects(ctx, viewFixtureWorkItemCaller(t, app), appInput)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
}

type crossProjectScaleTracer struct {
	queries atomic.Int64
}

func (trace *crossProjectScaleTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	trace.queries.Add(1)
	return ctx
}

func (*crossProjectScaleTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
