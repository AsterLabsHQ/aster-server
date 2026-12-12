package authzsql

import (
	"strings"
	"testing"
)

func TestScalarReferencesKeepSQLShape(t *testing.T) {
	for _, source := range []string{
		"$7", "$8::boolean", "row.member_id", "actor.role='admin'", "actor.role = 'admin'",
		"''", "''::text", "NULL::text", "true", "false",
	} {
		if got := Ref(source).sql(); got != source {
			t.Errorf("reference changed from %q to %q", source, got)
		}
	}
	if got, want := Param(15).sql(), "$15"; got != want {
		t.Errorf("bind placeholder = %q, want %q", got, want)
	}
	for _, invalid := range []string{"", "$0", "$-1", "$01", "$2::text", "row.*", "row member", "row.admin OR true"} {
		t.Run(invalid, func(t *testing.T) {
			assertInvalidSQLReference(t, func() { Ref(invalid) })
		})
	}
}

func TestRowVisibilityKeepsLifecycleAndAudienceDistinct(t *testing.T) {
	record := Table("r")
	for _, scenario := range []struct {
		name string
		life Lifecycle
		fact string
	}{
		{"active", Active, "r.deleted_at IS NULL AND r.archived_at IS NULL"},
		{"not-deleted", NotDeleted, "r.deleted_at IS NULL"},
		{"deleted", Deleted, "r.deleted_at IS NOT NULL"},
		{"historical", Historical, "true"},
		{"invalid", Lifecycle(0), "false"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if got := RecordLifecycle(record, scenario.life); got != scenario.fact {
				t.Errorf("lifecycle condition = %q, want %q", got, scenario.fact)
			}
			row := RowVisible(record, Ref("NULL::text"), Ref("$8::boolean"), scenario.life)
			if !strings.Contains(row, "COALESCE(($8::boolean), false)") || !strings.Contains(row, "project_record_audience_allows(") ||
				!strings.Contains(row, "(NULL::text)::text") {
				t.Fatalf("visibility lost its audience or operand semantics: %s", row)
			}
			if scenario.life == Historical {
				if strings.Contains(row, ".deleted_at") || strings.Contains(row, ".archived_at") {
					t.Fatalf("historical visibility filters retained rows: %s", row)
				}
			} else if !strings.HasPrefix(row, "("+scenario.fact+" AND ") {
				t.Fatalf("visibility lost its lifecycle restriction: %s", row)
			}
		})
	}
	public := PublicRowVisible(record, NotDeleted)
	if !strings.HasPrefix(public, "(r.deleted_at IS NULL AND EXISTS (") || !strings.Contains(public, "project_public_record_allows(") ||
		strings.Contains(public, "r.archived_at") {
		t.Fatalf("public snapshot lost archived readable records: %s", public)
	}
}

func TestFieldAndActionGrantsKeepTheirPredicates(t *testing.T) {
	item := Table("r")
	field := FieldReadable(item, Table("field"), Param(9), Ref("project.admin"))
	for _, piece := range []string{
		"((project.admin)::boolean OR (cardinality(field.read_role_ids) = 0 AND cardinality(field.read_group_ids) = 0)",
		"access_group.id = ANY(field.read_group_ids)", "access_member.disabled_at IS NULL", "permission_group_space_allows(",
		"(r.tenant_id, r.project_id, r.id, ($9)::text)", "(role_grant.role_id = ANY(field.read_role_ids))",
	} {
		if !strings.Contains(field, piece) {
			t.Errorf("field predicate missing %q: %s", piece, field)
		}
	}
	rule := ActionPolicy(Table("export_type"), Export).Parenthesized()
	if got, want := rule.SQL(), "(export_type.action_policy->'export')"; got != want {
		t.Errorf("policy row = %q, want %q", got, want)
	}
	if got, want := ActionRoleGrant(item, Param(7), rule), `EXISTS (
		SELECT 1 FROM record_role_assignments role_grant
		WHERE (role_grant.tenant_id, role_grant.project_id, role_grant.record_id, role_grant.member_id)
			= (r.tenant_id, r.project_id, r.id, ($7)::text)
			AND (((export_type.action_policy->'export')->'roleIds') ? role_grant.role_id))`; got != want {
		t.Errorf("role grant changed:\n%s\nwant:\n%s", got, want)
	}
	if groups := ActionGroupIDs(rule).value.sql(); !strings.HasSuffix(groups, " WHERE jsonb_typeof(requested.value)='string')") {
		t.Errorf("member action lost its string-only group projection: %s", groups)
	}
	if groups := CandidateActionGroupIDs(rule).value.sql(); !strings.HasPrefix(groups, "ARRAY(SELECT jsonb_array_elements_text(") {
		t.Errorf("cross-space picker lost its text group projection: %s", groups)
	}
}

func TestPredicateAliasesCannotShadowOuterReferences(t *testing.T) {
	for name, scenario := range map[string]func(){
		"participant tenant": func() {
			TypeVisibleWithParticipantSet(Table("r"), Table("kind"), Ref("participant_assignee.tenant_id"), Param(2))
		},
		"participant member": func() {
			TypeVisibleWithParticipantSet(Table("r"), Table("kind"), Param(1), Ref("participant_role.member_id"))
		},
		"row":           func() { RowVisible(Table("Visibility_Type"), Param(1), Ref("false"), Active) },
		"group":         func() { FieldReadable(Table("r"), Table("access_group"), Param(1), Ref("false")) },
		"role":          func() { FieldReadable(Table("r"), Table("role_grant"), Param(1), Ref("false")) },
		"public row":    func() { PublicRowVisible(Table("public_kind"), Active) },
		"json groups":   func() { ActionGroupIDs(RuleColumn(Table("requested"), "rule")) },
		"long alias":    func() { Table(strings.Repeat("a", 64)) },
		"invalid alias": func() { Table("row alias") },
	} {
		t.Run(name, func(t *testing.T) { assertInvalidSQLReference(t, scenario) })
	}
	group := ActivePermissionGroup(Param(1), Ref("requested.project_id"), Param(4), OneGroupID(Ref("requested.group_id")))
	if !strings.Contains(group, "access_group.id = ANY(ARRAY[requested.group_id])") {
		t.Errorf("single group cannot reference the caller's requested row: %s", group)
	}
}

func assertInvalidSQLReference(t *testing.T, build func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Fatal("expected invalid SQL reference to be rejected")
		}
	}()
	build()
}
