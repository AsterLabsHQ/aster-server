package server_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/searchfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

type equivalenceDecodedCursor struct {
	Score     int       `json:"r"`
	UpdatedAt time.Time `json:"u"`
	Kind      string    `json:"k"`
	ProjectID string    `json:"p"`
	ID        string    `json:"i"`
}

type equivalenceRawCursor struct {
	Scope     string    `json:"s"`
	Score     int       `json:"r"`
	UpdatedAt time.Time `json:"u"`
	Kind      string    `json:"k"`
	ProjectID string    `json:"p"`
	ID        string    `json:"i"`
}

type equivalencePage struct {
	Category          string                     `json:"category"`
	Total             *int                       `json:"total,omitempty"`
	TotalIsLowerBound bool                       `json:"totalIsLowerBound,omitempty"`
	NextCursor        *equivalenceDecodedCursor  `json:"nextCursor,omitempty"`
	Items             []searchfixture.SearchItem `json:"items"`
}

type equivalenceCaseSnapshot struct {
	Name   string            `json:"name"`
	Groups []equivalencePage `json:"groups"`
}

type equivalenceCanon struct {
	aliases map[string]string
	ordered []string
}

func newEquivalenceCanon() *equivalenceCanon {
	return &equivalenceCanon{aliases: map[string]string{}}
}

func (c *equivalenceCanon) register(realID, alias string) {
	if realID == "" {
		return
	}
	if _, exists := c.aliases[realID]; exists {
		return
	}
	c.aliases[realID] = alias
	c.ordered = append(c.ordered, realID)
}

func (c *equivalenceCanon) id(realID string) string {
	if alias, ok := c.aliases[realID]; ok {
		return alias
	}
	return realID
}

func (c *equivalenceCanon) path(raw string) string {
	out := raw
	for _, realID := range c.ordered {
		out = strings.ReplaceAll(out, realID, c.aliases[realID])
	}
	return out
}

func (c *equivalenceCanon) item(in searchfixture.SearchItem) searchfixture.SearchItem {
	out := in
	out.ID = c.id(in.ID)
	out.ProjectID = c.id(in.ProjectID)
	out.SpaceID = c.id(in.SpaceID)
	out.OwnerID = c.id(in.OwnerID)
	out.APIPath = c.path(in.APIPath)
	out.CreatedAt = in.CreatedAt.UTC()
	out.UpdatedAt = in.UpdatedAt.UTC()
	return out
}

func (c *equivalenceCanon) decodeCursor(t *testing.T, raw string) equivalenceRawCursor {
	t.Helper()
	body, err := base64.RawURLEncoding.DecodeString(raw)
	must(t, err)
	var cur equivalenceRawCursor
	must(t, json.Unmarshal(body, &cur))
	if cur.Scope == "" || cur.Score < 1 || cur.Score > 5 || cur.UpdatedAt.IsZero() {
		t.Fatalf("invalid decoded search cursor: %+v", cur)
	}
	return cur
}

func collectAllSearchPages(
	t *testing.T, ctx context.Context, repo *projectfixture.World, canon *equivalenceCanon,
	name string, actor testworld.Actor, input searchfixture.GlobalSearchInput, suggest bool, maxPages int,
) equivalenceCaseSnapshot {
	t.Helper()
	if suggest {
		res, err := suggestSearchNative(t, repo, ctx, actor, input.Query)
		must(t, err)
		snap := equivalenceCaseSnapshot{Name: name}
		for _, g := range res.Groups {
			page := equivalencePage{
				Category:          g.Category,
				Total:             g.Total,
				TotalIsLowerBound: g.TotalIsLowerBound,
				Items:             make([]searchfixture.SearchItem, 0, len(g.Items)),
			}
			for _, it := range g.Items {
				page.Items = append(page.Items, canon.item(it))
			}
			if g.NextCursor != "" {
				t.Fatalf("%s: suggest returned unexpected nextCursor %q", name, g.NextCursor)
			}
			snap.Groups = append(snap.Groups, page)
		}
		return snap
	}

	snap := equivalenceCaseSnapshot{Name: name}
	// First call captures all requested categories; then paginate each category that has a NextCursor
	// until NextCursor == "" (or maxPages reached).
	firstRes, err := globalSearchNative(t, repo, ctx, actor, input)
	must(t, err)
	for _, firstGroup := range firstRes.Groups {
		category := firstGroup.Category
		group := firstGroup
		seenKeys := map[string]struct{}{}
		var expectedScope string
		pageNum := 0
		for {
			pageNum++
			page := equivalencePage{
				Category:          group.Category,
				Total:             group.Total,
				TotalIsLowerBound: group.TotalIsLowerBound,
				Items:             make([]searchfixture.SearchItem, 0, len(group.Items)),
			}
			for _, it := range group.Items {
				key := it.Kind + "|" + it.ProjectID + "|" + it.ID
				if _, dup := seenKeys[key]; dup {
					t.Fatalf("%s category=%s page=%d returned duplicate item %s", name, category, pageNum, key)
				}
				seenKeys[key] = struct{}{}
				page.Items = append(page.Items, canon.item(it))
			}
			if group.NextCursor != "" {
				if len(group.Items) == 0 {
					t.Fatalf("%s category=%s page=%d returned cursor with empty items", name, category, pageNum)
				}
				decoded := canon.decodeCursor(t, group.NextCursor)
				if expectedScope == "" {
					expectedScope = decoded.Scope
				} else if decoded.Scope != expectedScope {
					t.Fatalf("%s category=%s page=%d cursor scope changed", name, category, pageNum)
				}
				last := group.Items[len(group.Items)-1]
				if decoded.Kind != last.Kind || decoded.ProjectID != last.ProjectID ||
					decoded.ID != last.ID || !decoded.UpdatedAt.Equal(last.UpdatedAt) {
					t.Fatalf("%s category=%s page=%d cursor %+v does not match last item %+v", name, category, pageNum, decoded, last)
				}
				page.NextCursor = &equivalenceDecodedCursor{
					Score:     decoded.Score,
					UpdatedAt: decoded.UpdatedAt.UTC(),
					Kind:      decoded.Kind,
					ProjectID: canon.id(decoded.ProjectID),
					ID:        canon.id(decoded.ID),
				}
			}
			snap.Groups = append(snap.Groups, page)
			if group.NextCursor == "" || (maxPages > 0 && pageNum >= maxPages) {
				break
			}
			nextInput := input
			nextInput.Categories = []string{category}
			nextInput.Cursors = map[string]string{category: group.NextCursor}
			nextRes, err := globalSearchNative(t, repo, ctx, actor, nextInput)
			must(t, err)
			if len(nextRes.Groups) != 1 || nextRes.Groups[0].Category != category {
				t.Fatalf("%s category=%s page=%d returned unexpected groups: %+v", name, category, pageNum+1, nextRes.Groups)
			}
			group = nextRes.Groups[0]
		}
	}
	return snap
}

func assertEquivalenceGolden(t *testing.T, goldenFile string, got []equivalenceCaseSnapshot) {
	t.Helper()
	var lines strings.Builder
	for _, tc := range got {
		line, err := json.Marshal(tc)
		must(t, err)
		lines.Write(line)
		lines.WriteByte('\n')
	}
	encoded := []byte(lines.String())
	path := filepath.Join("testdata", goldenFile)
	want, err := os.ReadFile(path)
	must(t, err)
	wantSnapshot := strings.ReplaceAll(string(want), "\r\n", "\n")
	if wantSnapshot != string(encoded) {
		wantLines := strings.Split(wantSnapshot, "\n")
		gotLines := strings.Split(string(encoded), "\n")
		for i := 0; i < min(len(wantLines), len(gotLines)); i++ {
			if wantLines[i] != gotLines[i] {
				t.Fatalf("equivalence snapshot mismatch in %s at case line %d:\nwant: %.300s\ngot:  %.300s",
					goldenFile, i+1, wantLines[i], gotLines[i])
			}
		}
		t.Fatalf("equivalence snapshot length mismatch in %s: want %d lines, got %d lines",
			goldenFile, len(wantLines), len(gotLines))
	}
}

func TestGlobalSearchEquivalenceOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	outsider := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))

	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "等价测试权限组", MemberIDs: []string{editor.MemberID},
	})
	must(t, err)

	definition := projectfixture.SampleDefinition()
	definition.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "public-note"},
		configmodel.ProjectFieldBinding{FieldID: "group-note", ReadGroupIDs: []string{group.ID}},
	)
	definition.Fields = append(definition.Fields,
		configmodel.ProjectField{ID: "public-note", Key: "public-note", Name: "公开说明", Kind: "rich_text"},
		configmodel.ProjectField{ID: "group-note", Key: "group-note", Name: "组内说明", Kind: "text"},
		configmodel.ProjectField{ID: "closed-audience", Key: "closed-audience", Name: "限制受众", Kind: "boolean"},
	)
	definition.Types[1].Visibility = "participants"
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{
			ID: "group-only", Key: "group-only", Name: "组内条目", ReadGroupIDs: []string{group.ID},
		},
		configmodel.ProjectWorkItemType{
			ID: "audience-only", Key: "audience-only", Name: "受众条目", RoleIDs: []string{"developer"},
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "closed-audience"}},
			VisibilityRules: []configmodel.WorkItemVisibilityRule{{
				ID: "only-audience", Name: "限制受众", Match: "all", Participants: true,
				Conditions: []configmodel.WorkItemVisibilityCondition{{
					FieldID: "closed-audience", Operator: "equals", Value: json.RawMessage("true"),
				}},
			}},
		},
	)

	// Create 3 projects in distinct spaces and order the two authorized projects deterministically by ID
	// so cross-project tie-breaks (project_id DESC) are 100% deterministic across runs.
	rawProj1 := newSearchAcceptanceProject(t, repo, admin, "共用词等价甲项目", definition)
	rawProj2 := newSearchAcceptanceProject(t, repo, admin, "共用词等价乙项目", definition)
	projLow, projHigh := rawProj1, rawProj2
	if projLow.ID > projHigh.ID {
		projLow, projHigh = projHigh, projLow
	}
	projUnauth := newSearchAcceptanceProject(t, repo, admin, "共用词无权项目", definition)

	canon := newEquivalenceCanon()
	canon.register(projLow.SpaceID, "SPACE_LOW")
	canon.register(projHigh.SpaceID, "SPACE_HIGH")
	canon.register(projUnauth.SpaceID, "SPACE_UNAUTH")
	canon.register(projLow.ID, "PROJ_LOW")
	canon.register(projHigh.ID, "PROJ_HIGH")
	canon.register(projUnauth.ID, "PROJ_UNAUTH")

	for _, proj := range []definitionmodel.Project{projLow, projHigh} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), proj.ID, editor.MemberID, "editor")
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), proj.ID, viewer.MemberID, "viewer")
		must(t, err)
	}

	// Catalog items (shared view + private view + metric board) to verify all-categories search too.
	sharedView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), projHigh.ID, viewsmodel.ViewInput{
		Name: "共用词共享视图", TypeID: "bug", Visibility: "shared", Mode: "list",
	})
	must(t, err)
	canon.register(sharedView.ID, "VIEW_SHARED")
	privateView, err := repo.Views.CreateView(ctx, viewFixtureActor(t, editor), projHigh.ID, viewsmodel.ViewInput{
		Name: "共用词个人视图", TypeID: "bug", Visibility: "private", Mode: "list",
	})
	must(t, err)
	canon.register(privateView.ID, "VIEW_PRIVATE")
	board, err := repo.Views.CreateMetricBoard(ctx, viewFixtureActor(t, admin), viewsmodel.MetricBoardScope{ProjectID: projHigh.ID}, viewsmodel.MetricBoardInput{
		Name: "共用词项目看板",
	})
	must(t, err)
	canon.register(board.ID, "BOARD_HIGH")

	base := time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)
	// Pin both storage and public metadata clocks for deterministic catalog sorting.
	_, err = db.ExecContext(ctx, `UPDATE project_views SET created_at=$3,updated_at=$4,search_metadata_changed_at=$4
		WHERE (tenant_id,project_id,id)=($1,$2,$5)`,
		admin.TenantID, projHigh.ID, base, base.Add(1*time.Hour), sharedView.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE project_views SET created_at=$3,updated_at=$4,search_metadata_changed_at=$4
		WHERE (tenant_id,project_id,id)=($1,$2,$5)`,
		admin.TenantID, projHigh.ID, base, base.Add(2*time.Hour), privateView.ID)
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE metric_boards SET created_at=$3,updated_at=$4,search_metadata_changed_at=$4
		WHERE (tenant_id,id)=($1,$2)`,
		admin.TenantID, board.ID, base, base.Add(3*time.Hour))
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE projects SET created_at=$3,updated_at=$4,search_metadata_changed_at=$4
		WHERE (tenant_id,id)=($1,$2)`,
		admin.TenantID, projLow.ID, base, base.Add(4*time.Hour))
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE projects SET created_at=$3,updated_at=$4,search_metadata_changed_at=$4
		WHERE (tenant_id,id)=($1,$2)`,
		admin.TenantID, projHigh.ID, base, base.Add(5*time.Hour))
	must(t, err)
	_, err = db.ExecContext(ctx, `UPDATE projects SET created_at=$3,updated_at=$4,search_metadata_changed_at=$4
		WHERE (tenant_id,id)=($1,$2)`,
		admin.TenantID, projUnauth.ID, base, base.Add(6*time.Hour))
	must(t, err)

	addRec := func(alias string, actor testworld.Actor, proj definitionmodel.Project, input workitemmodel.CreateWorkItemInput, createdMin, updatedMin int) workitemmodel.Record {
		t.Helper()
		rec := searchFixtureRecord(t, repo, actor, proj.ID, input)
		searchFixtureTimes(t, db, admin, proj.ID, rec.ID,
			base.Add(time.Duration(createdMin)*time.Minute),
			base.Add(time.Duration(updatedMin)*time.Minute))
		canon.register(rec.ID, alias)
		return rec
	}

	// Score tier 5 (exact), tier 4 (prefix), tier 3 (contains), tier 1 (desc/comment), multi-scope, ties, permissions.
	addRec("REC_EXACT_LOW", admin, projLow, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "共用词"}, 10, 100)
	addRec("REC_EXACT_HIGH", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "共用词"}, 10, 100) // exact cross-project tie with REC_EXACT_LOW!
	addRec("REC_PREFIX_1", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "共用词前缀一"}, 11, 110)
	addRec("REC_PREFIX_2", editor, projLow, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "共用词前缀二", AssigneeIDs: []string{viewer.MemberID}}, 12, 120)
	// Same-project tie pair: sort IDs deterministically after creation.
	rawTieA := searchFixtureRecord(t, repo, admin, projHigh.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "共用词同项目并列"})
	rawTieB := searchFixtureRecord(t, repo, admin, projHigh.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "共用词同项目并列"})
	tieLow, tieHigh := rawTieA, rawTieB
	if tieLow.ID > tieHigh.ID {
		tieLow, tieHigh = tieHigh, tieLow
	}
	searchFixtureTimes(t, db, admin, projHigh.ID, tieLow.ID, base.Add(13*time.Minute), base.Add(115*time.Minute))
	searchFixtureTimes(t, db, admin, projHigh.ID, tieHigh.ID, base.Add(13*time.Minute), base.Add(115*time.Minute))
	canon.register(tieLow.ID, "REC_TIE_LOW")
	canon.register(tieHigh.ID, "REC_TIE_HIGH")

	addRec("REC_CONTAINS", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "中段共用词标题"}, 14, 130)
	multi := addRec("REC_MULTI_SCOPE", admin, projHigh, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "共用词全范围",
		Values: map[string]json.RawMessage{
			"public-note": json.RawMessage(`"公开正文提及 **共用词** 细节"`),
			"evidence":    json.RawMessage(`"质量角色可见 共用词 仅QA"`),
			"group-note":  json.RawMessage(`"权限组可见 共用词 组凭证"`),
		},
		RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	}, 15, 140)
	_, err = repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), projHigh.ID, multi.ID, workitemfixture.CreateRecordCommentInput{Body: "评论提及 **共用词** 确认"}, "")
	must(t, err)
	searchFixtureTimes(t, db, admin, projHigh.ID, multi.ID, base.Add(15*time.Minute), base.Add(140*time.Minute))

	addRec("REC_DESC_PUBLIC", admin, projHigh, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "说明公开载体",
		Values: map[string]json.RawMessage{"public-note": json.RawMessage(`"正文含 **共用词** 与独立说明词"`)},
	}, 16, 150)
	addRec("REC_DESC_ROLE_ONLY", admin, projHigh, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "角色受限说明载体",
		Values:          map[string]json.RawMessage{"evidence": json.RawMessage(`"仅QA能搜到 共用词 机密角色词"`)},
		RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	}, 17, 155)
	addRec("REC_DESC_GROUP_ONLY", admin, projHigh, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "组受限说明载体",
		Values: map[string]json.RawMessage{"group-note": json.RawMessage(`"仅权限组能搜到 共用词 机密组词"`)},
	}, 18, 160)

	commentRec := addRec("REC_COMMENT_ONLY", admin, projLow, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "评论独立载体"}, 19, 165)
	_, err = repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), projLow.ID, commentRec.ID, workitemfixture.CreateRecordCommentInput{Body: "仅评论里出现 **共用词** 与独立评论词"}, "")
	must(t, err)
	deletedComment, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), projLow.ID, commentRec.ID, workitemfixture.CreateRecordCommentInput{Body: "已删评论专用词"}, "")
	must(t, err)
	must(t, repo.WorkItems.DeleteRecordComment(ctx, workItemActorForAPITest(t, admin), projLow.ID, commentRec.ID, deletedComment.ID, deletedComment.Revision))
	searchFixtureTimes(t, db, admin, projLow.ID, commentRec.ID, base.Add(19*time.Minute), base.Add(165*time.Minute))

	// Visibility rules, participants, group-only, completed, archived, deleted, unauthorized project.
	addRec("REC_PARTICIPANT_EDITOR", admin, projHigh, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "共用词参与人条目", AssigneeIDs: []string{editor.MemberID},
	}, 20, 170)
	addRec("REC_GROUP_TYPE", admin, projHigh, workitemmodel.CreateWorkItemInput{
		TypeID: "group-only", Title: "共用词组类型条目",
	}, 21, 175)
	addRec("REC_AUDIENCE_RESTRICTED", admin, projHigh, workitemmodel.CreateWorkItemInput{
		TypeID: "audience-only", Title: "共用词受众受限条目",
		Values: map[string]json.RawMessage{"closed-audience": json.RawMessage("true")},
	}, 22, 180)
	addRec("REC_AUDIENCE_PUBLIC", admin, projHigh, workitemmodel.CreateWorkItemInput{
		TypeID: "audience-only", Title: "共用词受众公开条目",
	}, 23, 185)

	completed := addRec("REC_COMPLETED", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "共用词已完成条目"}, 24, 190)
	closed := "closed"
	completed, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, projHigh.ID, completed.ID, workitemtx.UpdateRecordTxInput{Revision: completed.Revision, Status: &closed})
	must(t, err)
	searchFixtureTimes(t, db, admin, projHigh.ID, completed.ID, base.Add(24*time.Minute), base.Add(190*time.Minute))

	archived := addRec("REC_ARCHIVED", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "共用词已归档条目"}, 25, 195)
	archived, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), projHigh.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, projHigh.ID, archived.ID), true)
	must(t, err)
	searchFixtureTimes(t, db, admin, projHigh.ID, archived.ID, base.Add(25*time.Minute), base.Add(195*time.Minute))

	deleted := addRec("REC_DELETED", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "共用词已删除条目"}, 26, 200)
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), projHigh.ID, deleted.ID, lifecycleFixtureRevision(t, repo, admin, projHigh.ID, deleted.ID)))

	addRec("REC_UNAUTH", admin, projUnauth, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "共用词无权条目"}, 27, 205)

	// Pinyin + ASCII + short-query records.
	addRec("REC_PY_HAN", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "接口评审"}, 30, 210)
	addRec("REC_PY_HAN_PREFIX", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "接口评审扩展任务"}, 31, 215)
	addRec("REC_PY_LITERAL_EXACT", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "ＪＫＰＳ"}, 32, 220)
	addRec("REC_PY_LITERAL_PREFIX", admin, projLow, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "jkps前缀项"}, 33, 225)
	addRec("REC_PY_LITERAL_CONTAINS", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "中段jkps标记"}, 34, 230)
	addRec("REC_ASCII_SHORT_A", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "alpha条目"}, 35, 235)
	addRec("REC_ASCII_EXACT_A", admin, projLow, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "a"}, 36, 240)
	addRec("REC_ASCII_EXACT_JK", admin, projHigh, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "jk"}, 37, 245)

	// Application identity granted ONLY projHigh (not projLow, not projUnauth).
	appScopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeProjectsRead}
	cred := installViewFixtureApp(t, repo, admin, projHigh, "等价测试应用", "viewer", appScopes)
	appActor := issueViewFixtureApp(t, repo, cred, appScopes)

	createdFrom := base.Add(11 * time.Minute)
	createdTo := base.Add(19 * time.Minute)
	updatedFrom := base.Add(115 * time.Minute)
	updatedTo := base.Add(165 * time.Minute)

	type searchCase struct {
		name    string
		actor   testworld.Actor
		input   searchfixture.GlobalSearchInput
		suggest bool
	}

	cases := []searchCase{
		// 1. All categories + multi-page continuation for admin, editor, viewer, outsider, app.
		{"all_cats_admin_common", admin, searchfixture.GlobalSearchInput{Query: "共用词", Limit: 3}, false},
		{"all_cats_editor_common", editor, searchfixture.GlobalSearchInput{Query: "共用词", Limit: 3}, false},
		{"all_cats_viewer_common", viewer, searchfixture.GlobalSearchInput{Query: "共用词", Limit: 3}, false},
		{"all_cats_outsider_common", outsider, searchfixture.GlobalSearchInput{Query: "共用词", Limit: 3}, false},
		{"all_cats_app_common", appActor, searchfixture.GlobalSearchInput{Query: "共用词", Limit: 3}, false},

		// 2. MatchScopes combinations.
		{"scope_title_only_editor", editor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, MatchScopes: []string{"title"}, Limit: 3}, false},
		{"scope_desc_only_editor", editor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, MatchScopes: []string{"description"}, Limit: 2}, false},
		{"scope_desc_only_viewer", viewer, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, MatchScopes: []string{"description"}, Limit: 2}, false},
		{"scope_comment_only_editor", editor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, MatchScopes: []string{"comment"}, Limit: 2}, false},
		{"scope_comment_only_app", appActor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, MatchScopes: []string{"comment"}, Limit: 2}, false},
		{"scope_desc_comment_editor", editor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, MatchScopes: []string{"description", "comment"}, Limit: 2}, false},

		// 3. Field-level secrets & deleted comments (low-hit / zero-hit).
		{"secret_role_editor", editor, searchfixture.GlobalSearchInput{Query: "机密角色词", Categories: []string{searchfixture.SearchWorkItems}, Limit: 5}, false},
		{"secret_role_viewer", viewer, searchfixture.GlobalSearchInput{Query: "机密角色词", Categories: []string{searchfixture.SearchWorkItems}, Limit: 5}, false},
		{"secret_group_editor", editor, searchfixture.GlobalSearchInput{Query: "机密组词", Categories: []string{searchfixture.SearchWorkItems}, Limit: 5}, false},
		{"secret_group_viewer", viewer, searchfixture.GlobalSearchInput{Query: "机密组词", Categories: []string{searchfixture.SearchWorkItems}, Limit: 5}, false},
		{"deleted_comment_zero", admin, searchfixture.GlobalSearchInput{Query: "已删评论专用词", Categories: []string{searchfixture.SearchWorkItems}, Limit: 5}, false},
		{"zero_hit_query", editor, searchfixture.GlobalSearchInput{Query: "完全不存在词条", Limit: 5}, false},

		// 4. Short 1-2 char queries (Chinese + ASCII).
		{"short_1_han", editor, searchfixture.GlobalSearchInput{Query: "共", Categories: []string{searchfixture.SearchWorkItems}, Limit: 3}, false},
		{"short_2_han", editor, searchfixture.GlobalSearchInput{Query: "共用", Categories: []string{searchfixture.SearchWorkItems}, Limit: 3}, false},
		{"short_1_ascii", editor, searchfixture.GlobalSearchInput{Query: "a", Categories: []string{searchfixture.SearchWorkItems}, Limit: 3}, false},
		{"short_2_ascii", editor, searchfixture.GlobalSearchInput{Query: "jk", Categories: []string{searchfixture.SearchWorkItems}, Limit: 3}, false},

		// 5. Pinyin queries (full, initials, spaced >= 3, fullwidth, spaced 2-char).
		{"pinyin_initials_jkps", editor, searchfixture.GlobalSearchInput{Query: "jkps", Categories: []string{searchfixture.SearchWorkItems}, Limit: 2}, false},
		{"pinyin_fullwidth_jkps", editor, searchfixture.GlobalSearchInput{Query: "ＪＫＰＳ", Categories: []string{searchfixture.SearchWorkItems}, Limit: 2}, false},
		{"pinyin_full_jiekoupingshen", editor, searchfixture.GlobalSearchInput{Query: "jiekoupingshen", Categories: []string{searchfixture.SearchWorkItems}, Limit: 2}, false},
		{"pinyin_spaced_kou_ping", editor, searchfixture.GlobalSearchInput{Query: "kou ping", Categories: []string{searchfixture.SearchWorkItems}, Limit: 2}, false},
		{"pinyin_spaced_j_k_p_s", editor, searchfixture.GlobalSearchInput{Query: "j k p s", Categories: []string{searchfixture.SearchWorkItems}, Limit: 2}, false},
		{"pinyin_spaced_2_j_k", editor, searchfixture.GlobalSearchInput{Query: "j k", Categories: []string{searchfixture.SearchWorkItems}, Limit: 2}, false},

		// 6. All filters (type, creator, participant, archived, completed, date ranges, space, project).
		{"filter_type_requirement", editor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, TypeIDs: []string{"requirement"}, Limit: 5}, false},
		{"filter_type_multi", editor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, TypeIDs: []string{"group-only", "audience-only"}, Limit: 2}, false},
		{"filter_creator_editor", editor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, CreatorIDs: []string{editor.MemberID}, Limit: 5}, false},
		{"filter_participant_viewer", editor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, ParticipantIDs: []string{viewer.MemberID}, Limit: 5}, false},
		{"filter_participant_editor", admin, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, ParticipantIDs: []string{editor.MemberID}, Limit: 2}, false},
		{"filter_include_completed", editor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, IncludeCompleted: true, Limit: 4}, false},
		{"filter_include_archived_editor", editor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, IncludeArchived: true, Limit: 4}, false},
		{"filter_include_archived_app", appActor, searchfixture.GlobalSearchInput{Query: "共用词", Categories: []string{searchfixture.SearchWorkItems}, IncludeArchived: true, IncludeCompleted: true, Limit: 4}, false},
		{"filter_date_ranges", editor, searchfixture.GlobalSearchInput{
			Query: "共用词", Categories: []string{searchfixture.SearchWorkItems},
			CreatedFrom: &createdFrom, CreatedTo: &createdTo, UpdatedFrom: &updatedFrom, UpdatedTo: &updatedTo, Limit: 2,
		}, false},
		{"filter_space_low", editor, searchfixture.GlobalSearchInput{Query: "共用词", SpaceIDs: []string{projLow.SpaceID}, Limit: 2}, false},
		{"filter_project_high_and_unauth", editor, searchfixture.GlobalSearchInput{Query: "共用词", ProjectIDs: []string{projHigh.ID, projUnauth.ID}, Limit: 3}, false},

		// 7. SuggestSearch (member + app).
		{"suggest_short_editor", editor, searchfixture.GlobalSearchInput{Query: "共用"}, true},
		{"suggest_pinyin_editor", editor, searchfixture.GlobalSearchInput{Query: "jkps"}, true},
		{"suggest_common_editor", editor, searchfixture.GlobalSearchInput{Query: "共用词"}, true},
		{"suggest_common_app", appActor, searchfixture.GlobalSearchInput{Query: "共用词"}, true},
	}

	got := make([]equivalenceCaseSnapshot, 0, len(cases))
	for _, tc := range cases {
		got = append(got, collectAllSearchPages(t, ctx, repo, canon, tc.name, tc.actor, tc.input, tc.suggest, 0))
	}
	assertEquivalenceGolden(t, "global_search_equivalence_golden.json", got)
}

func TestGlobalSearchEquivalenceHighHitCapOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}

	definition := configmodel.ProjectDefinition{
		Types: []configmodel.ProjectWorkItemType{
			{ID: "case", Key: "case", Name: "业务事项", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "description"}}},
			{ID: "private-case", Key: "private-case", Name: "私密事项", Visibility: "participants", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "description"}}},
		},
		Fields: []configmodel.ProjectField{
			{ID: "description", Key: "description", Name: "说明", Kind: "rich_text"},
		},
	}

	rawP1 := newSearchAcceptanceProject(t, repo, admin, "高命中等价甲", definition)
	rawP2 := newSearchAcceptanceProject(t, repo, admin, "高命中等价乙", definition)
	projLow, projHigh := rawP1, rawP2
	if projLow.ID > projHigh.ID {
		projLow, projHigh = projHigh, projLow
	}
	projUnauth := newSearchAcceptanceProject(t, repo, admin, "高命中等价无权", definition)

	canon := newEquivalenceCanon()
	canon.register(projLow.SpaceID, "SPACE_LOW")
	canon.register(projHigh.SpaceID, "SPACE_HIGH")
	canon.register(projUnauth.SpaceID, "SPACE_UNAUTH")
	canon.register(projLow.ID, "PROJ_LOW")
	canon.register(projHigh.ID, "PROJ_HIGH")
	canon.register(projUnauth.ID, "PROJ_UNAUTH")

	for _, proj := range []definitionmodel.Project{projLow, projHigh} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), proj.ID, reader.MemberID, "viewer")
		must(t, err)
	}

	var revLow, revHigh, revUnauth int64
	must(t, db.QueryRowContext(ctx, `SELECT max(revision) FROM project_config_revisions WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, projLow.ID).Scan(&revLow))
	must(t, db.QueryRowContext(ctx, `SELECT max(revision) FROM project_config_revisions WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, projHigh.ID).Scan(&revHigh))
	must(t, db.QueryRowContext(ctx, `SELECT max(revision) FROM project_config_revisions WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, projUnauth.ID).Scan(&revUnauth))

	// Seed 1,320 deterministic records across projLow (620), projHigh (620), projUnauth (80)
	// spanning all 5 score tiers for query "jkps" (exact/prefix/contains/pinyin/desc/comment) and > 1,000 visible hits for "批量高命中".
	// Fixed UUIDv7 IDs ensure deterministic tie-breaks even when updated_at is intentionally shared!
	seedBulk := func(proj definitionmodel.Project, rev int64, offset, count int, grantReader bool) {
		t.Helper()
		_, err := db.ExecContext(ctx, `WITH fixture AS MATERIALIZED (
			SELECT seed.n,
				('0199f002-0000-7000-8000-' || lpad(to_hex(seed.n), 12, '0'))::uuid AS id,
				timestamptz '2026-04-01 00:00:00+00' + ((seed.n / 4) * interval '1 minute') AS ts,
				lpad(seed.n::text, 5, '0') AS code
			FROM generate_series($5::int, $6::int) AS seed(n)
		), inserted AS (
			INSERT INTO records (tenant_id, project_id, id, type_id, title, status, attributes, config_revision, flow_key,
				created_by_member_id, created_at, updated_at, record_header_changed_at,
				archived_at, deleted_at, deleted_by_member_id, record_recycle_stamp, revision)
			SELECT $1, $2, fixture.id,
				CASE WHEN fixture.n % 25 = 0 THEN 'private-case' ELSE 'case' END,
				CASE
					WHEN fixture.n % 620 = 1 THEN '批量高命中'
					WHEN fixture.n % 620 = 2 THEN 'jkps'
					WHEN fixture.n % 620 BETWEEN 3 AND 15 THEN 'jkps前缀 ' || fixture.code
					WHEN fixture.n % 620 BETWEEN 16 AND 30 THEN '前导jkps包含 ' || fixture.code
					WHEN fixture.n % 620 BETWEEN 31 AND 50 THEN '接口评审 ' || fixture.code
					WHEN fixture.n % 10 IN (0,1,2,3,4,5,6,7,8) THEN '批量高命中 #' || fixture.code
					ELSE '中段批量高命中 #' || fixture.code
				END,
				CASE WHEN fixture.n % 40 = 0 THEN 'done' ELSE 'todo' END,
				jsonb_build_object('description',
					CASE
						WHEN fixture.n % 620 BETWEEN 51 AND 75 THEN '说明正文含 **jkps** 片段 ' || fixture.code
						WHEN fixture.n % 17 = 0 THEN '说明正文也含 **批量高命中** 片段 ' || fixture.code
						ELSE '普通说明 ' || fixture.code
					END),
				$4, '', $3, fixture.ts, fixture.ts + interval '2 hours', fixture.ts + interval '2 hours',
				CASE WHEN fixture.n % 60 = 0 THEN fixture.ts + interval '2 hours' END,
				CASE WHEN fixture.n % 97 = 0 THEN fixture.ts + interval '2 hours' END,
				CASE WHEN fixture.n % 97 = 0 THEN $3 END,
				CASE WHEN fixture.n % 97 = 0 THEN gen_random_uuid() END,
				1
			FROM fixture
			RETURNING tenant_id, project_id, id, created_at, deleted_at
		), assignees AS (
			INSERT INTO record_assignees (tenant_id, project_id, record_id, member_id)
			SELECT inserted.tenant_id, inserted.project_id, inserted.id, $8
			FROM inserted JOIN fixture USING (id)
			WHERE $7::bool AND fixture.n % 50 = 0
		)
		INSERT INTO record_comments (id, tenant_id, project_id, record_id, author_member_id, body, created_at, updated_at)
		SELECT ('0199f003-0000-7000-8000-' || lpad(to_hex(fixture.n), 12, '0'))::uuid,
			inserted.tenant_id, inserted.project_id, inserted.id, $3,
			CASE WHEN fixture.n % 620 BETWEEN 76 AND 90 THEN '评论里含 **jkps** 批注 ' || fixture.code
				ELSE '评论里含 **批量高命中** 批注 ' || fixture.code END,
			inserted.created_at + interval '10 minutes', inserted.created_at + interval '10 minutes'
		FROM inserted JOIN fixture USING (id)
		WHERE inserted.deleted_at IS NULL AND (fixture.n % 620 BETWEEN 76 AND 90 OR fixture.n % 23 = 0)`,
			admin.TenantID, proj.ID, admin.MemberID, rev, offset, offset+count-1, grantReader, reader.MemberID)
		must(t, err)
	}

	seedBulk(projLow, revLow, 1, 620, true)
	seedBulk(projHigh, revHigh, 621, 620, true)
	seedBulk(projUnauth, revUnauth, 1241, 80, false)

	_, err := repo.SearchWrite.ReindexSearch(ctx, "")
	must(t, err)

	// Application granted both projLow and projHigh.
	appScopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeProjectsRead}
	cred := installViewFixtureApp(t, repo, admin, projLow, "高命中等价应用", "viewer", appScopes)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, cred.Installation.ID, projHigh.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	appActor := issueViewFixtureApp(t, repo, cred, appScopes)

	// Test:
	// 1) "批量高命中" (> 1000 visible hits -> total=1000, totalIsLowerBound=true), paginate ALL pages with limit=100 + first 4 pages with limit=7
	// 2) "jkps" spanning ALL 5 score tiers (5 exact -> 4 prefix -> 3 contains -> 2 pinyin -> 1 description/comment), paginate ALL pages with limit=11
	// 3) Both member & app, title-only vs all scopes, IncludeCompleted + IncludeArchived, SuggestSearch.
	got := []equivalenceCaseSnapshot{
		collectAllSearchPages(t, ctx, repo, canon, "dense_over_cap_limit7_5pages", reader, searchfixture.GlobalSearchInput{
			Query: "批量高命中", Categories: []string{searchfixture.SearchWorkItems}, Limit: 7,
		}, false, 5),
		collectAllSearchPages(t, ctx, repo, canon, "dense_over_cap_all_pages_limit100", reader, searchfixture.GlobalSearchInput{
			Query: "批量高命中", Categories: []string{searchfixture.SearchWorkItems}, Limit: 100,
		}, false, 0),
		collectAllSearchPages(t, ctx, repo, canon, "dense_over_cap_title_only_5pages", reader, searchfixture.GlobalSearchInput{
			Query: "批量高命中", Categories: []string{searchfixture.SearchWorkItems}, MatchScopes: []string{"title"}, Limit: 10,
		}, false, 5),
		collectAllSearchPages(t, ctx, repo, canon, "dense_over_cap_app_all_pages_limit100", appActor, searchfixture.GlobalSearchInput{
			Query: "批量高命中", Categories: []string{searchfixture.SearchWorkItems}, IncludeArchived: true, IncludeCompleted: true, Limit: 100,
		}, false, 0),
		collectAllSearchPages(t, ctx, repo, canon, "dense_all_5_tiers_jkps_all_pages", reader, searchfixture.GlobalSearchInput{
			Query: "jkps", Categories: []string{searchfixture.SearchWorkItems}, Limit: 11,
		}, false, 0),
		collectAllSearchPages(t, ctx, repo, canon, "dense_all_5_tiers_jkps_app_all_pages", appActor, searchfixture.GlobalSearchInput{
			Query: "jkps", Categories: []string{searchfixture.SearchWorkItems}, Limit: 11,
		}, false, 0),
		collectAllSearchPages(t, ctx, repo, canon, "dense_desc_only_all_pages", reader, searchfixture.GlobalSearchInput{
			Query: "批量高命中", Categories: []string{searchfixture.SearchWorkItems}, MatchScopes: []string{"description"}, Limit: 13,
		}, false, 0),
		collectAllSearchPages(t, ctx, repo, canon, "dense_suggest_member", reader, searchfixture.GlobalSearchInput{Query: "批量高命中"}, true, 0),
		collectAllSearchPages(t, ctx, repo, canon, "dense_suggest_jkps_app", appActor, searchfixture.GlobalSearchInput{Query: "jkps"}, true, 0),
	}
	assertEquivalenceGolden(t, "global_search_equivalence_high_hit_golden.json", got)
}
