package identity

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
)

func TestNormalizeOrganizationReportingLines(t *testing.T) {
	omitted, err := normalizeOrganizationReportingLines(nil)
	if err != nil || omitted != nil {
		t.Fatalf("omitted reporting lines = %#v, %v", omitted, err)
	}
	empty := []identitybiz.OrganizationReportingLine{}
	cleared, err := normalizeOrganizationReportingLines(&empty)
	if err != nil || cleared == nil || len(cleared) != 0 {
		t.Fatalf("explicit empty reporting lines = %#v, %v", cleared, err)
	}

	lead := identitybiz.OrganizationReportingLine{MemberID: "lead", ManagerID: "head"}
	staff := identitybiz.OrganizationReportingLine{MemberID: "staff", ManagerID: "lead"}
	input := []identitybiz.OrganizationReportingLine{staff, lead}
	got, err := normalizeOrganizationReportingLines(&input)
	if err != nil || !slices.Equal(got, []identitybiz.OrganizationReportingLine{lead, staff}) || input[0] != staff {
		t.Fatalf("normalizing changed the caller input or produced the wrong order: got %#v, input %#v, error %v", got, input, err)
	}
	chain := make([]identitybiz.OrganizationReportingLine, 0, maxOrganizationReportingHops+1)
	for index := range maxOrganizationReportingHops + 1 {
		chain = append(chain, identitybiz.OrganizationReportingLine{MemberID: fmt.Sprintf("member-%02d", index+1),
			ManagerID: fmt.Sprintf("member-%02d", index)})
	}
	maxDepth := chain[:maxOrganizationReportingHops]
	if _, err := normalizeOrganizationReportingLines(&maxDepth); err != nil {
		t.Fatalf("max depth should be permitted: %v", err)
	}

	for _, test := range []struct {
		name  string
		lines []identitybiz.OrganizationReportingLine
	}{
		{"beyond max depth", chain},
		{"multiple managers", []identitybiz.OrganizationReportingLine{lead, {MemberID: "lead", ManagerID: "another-head"}}},
		{"self report", []identitybiz.OrganizationReportingLine{{MemberID: "lead", ManagerID: "lead"}}},
		{"cycle alongside valid chain", []identitybiz.OrganizationReportingLine{lead, staff, {MemberID: "a", ManagerID: "b"}, {MemberID: "b", ManagerID: "a"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := normalizeOrganizationReportingLines(&test.lines); err == nil {
				t.Fatal("invalid reporting lines accepted")
			}
		})
	}
}

func TestOrganizationReportingLineInputMarshaling(t *testing.T) {
	empty := []identitybiz.OrganizationReportingLine{}
	for _, test := range []struct {
		input *[]identitybiz.OrganizationReportingLine
		want  string
	}{
		{nil, ""},
		{&empty, "[]"},
	} {
		encoded, err := json.Marshal(identitybiz.OrganizationDirectoryInput{Departments: []identitybiz.OrganizationDepartmentInput{}, ReportingLines: test.input})
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		if got := string(fields["reportingLines"]); got != test.want {
			t.Fatalf("encoded reportingLines = %q, want %q", got, test.want)
		}
	}
}
