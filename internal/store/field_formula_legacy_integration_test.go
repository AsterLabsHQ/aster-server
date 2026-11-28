package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestLegacyProjectFormulaOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	actor := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := repo.CreateProject(ctx, actor, store.CreateProjectInput{Name: "计算报价"})
	must(t, err)
	config, err := repo.Config(ctx, actor, project.ID)
	must(t, err)
	config.Types = []store.Type{{ID: "quote", Key: "quote", Name: "报价", Fields: []store.Field{
		{ID: "price", Key: "price", Name: "单价", Kind: "number"},
		{ID: "twice", Key: "twice", Name: "两件总价", Kind: "formula", Formula: &store.FormulaDefinition{ResultKind: "number",
			Expression: store.FormulaExpression{Op: "multiply", Args: []store.FormulaExpression{
				{Op: "field", FieldID: "price"}, {Op: "literal", Kind: "number", Value: json.RawMessage(`2`)},
			}},
		}},
	}}}
	_, err = repo.PublishConfig(ctx, actor, project.ID, config)
	must(t, err)
	resaved, err := repo.Config(ctx, actor, project.ID)
	must(t, err)
	if field := resaved.Types[0].Fields[1]; field.Formula == nil || field.Formula.Expression.Args[0].FieldID != "price" {
		t.Fatalf("formula configuration was not persisted: %+v", field)
	}
	values := map[string]json.RawMessage{"price": json.RawMessage(`9007199254740991.00003`)}
	item, err := repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{TypeID: "quote", Title: "报价一", Values: values}, "")
	must(t, err)
	if result := string(item.Values["twice"]); result != `"18014398509481982.00006"` {
		t.Fatalf("formula result: %s", result)
	}
	var persisted bool
	must(t, db.QueryRowContext(ctx, `SELECT attributes ? 'twice' FROM records WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
		actor.TenantID, project.ID, item.ID).Scan(&persisted))
	if persisted {
		t.Fatal("formula result was stored as a record input")
	}
	for _, raw := range []string{`null`, `"0"`} {
		_, err := repo.UpdateRecord(ctx, actor, project.ID, item.ID, store.UpdateRecordInput{Revision: item.Revision,
			Values: map[string]json.RawMessage{"twice": json.RawMessage(raw)}})
		requireDomainError(t, err, http.StatusBadRequest, "formula_field_read_only")
	}
	_, err = repo.CreateRecord(ctx, actor, project.ID, store.CreateRecordInput{TypeID: "quote", Title: "不接受伪造", Values: map[string]json.RawMessage{
		"twice": json.RawMessage(`"17"`),
	}}, "")
	requireDomainError(t, err, http.StatusBadRequest, "formula_field_read_only")
	draft, err := repo.SpaceDraft(ctx, actor, project.SpaceID)
	must(t, err)
	imported, err := repo.ImportProjectSpaceDraft(ctx, actor, project.SpaceID, project.ID, draft.Revision)
	must(t, err)
	if field := imported.Fields[1]; field.Formula == nil || field.Formula.Expression.Args[0].FieldID != "price" {
		t.Fatalf("imported formula lost its dependency: %+v", field)
	}
}
