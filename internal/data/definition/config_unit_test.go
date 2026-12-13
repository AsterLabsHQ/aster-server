package definition

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func TestNormalizeProjectTemplateParts(t *testing.T) {
	all := []string{templatePartSharedViews, templatePartModules, templatePartAutomationTemplates, templatePartTaskTemplates}
	input := definitionbiz.CreateProjectInput{TemplateID: "software", TemplateParts: &all}
	if err := normalizeProjectTemplateParts(&input); err != nil {
		t.Fatalf("unexpected error for all parts: %v", err)
	}
	if input.TemplateParts != nil {
		t.Fatalf("expected all parts to normalize to nil, got %v", *input.TemplateParts)
	}

	dup := []string{templatePartModules, templatePartModules}
	if err := normalizeProjectTemplateParts(&definitionbiz.CreateProjectInput{TemplateID: "software", TemplateParts: &dup}); err == nil {
		t.Fatal("expected duplicate template parts error")
	}

	empty := []string{}
	input = definitionbiz.CreateProjectInput{TemplateID: "software", TemplateParts: &empty}
	if err := normalizeProjectTemplateParts(&input); err != nil {
		t.Fatalf("unexpected error for empty slice: %v", err)
	}
	if input.TemplateParts == nil || len(*input.TemplateParts) != 0 {
		t.Fatalf("expected non-nil empty slice, got %v", input.TemplateParts)
	}
}

func TestNormalizeProjectTemplateTitle(t *testing.T) {
	name, desc := "  研发模板  ", "  标准流程  "
	if err := normalizeProjectTemplateTitle(&name, &desc); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if name != "研发模板" || desc != "标准流程" {
		t.Fatalf("got (%q, %q)", name, desc)
	}
	blank := "   "
	if err := normalizeProjectTemplateTitle(&blank, &desc); err == nil {
		t.Fatal("expected blank template name error")
	}
}

func TestValidateProjectTemplateUpgradeInput(t *testing.T) {
	if err := validateProjectTemplateUpgradeInput(definitionbiz.ProjectTemplateUpgradeInput{}); err == nil {
		t.Fatal("expected empty projects error")
	}
	valid := definitionbiz.ProjectTemplateUpgradeInput{
		TemplateRevision: 2,
		Projects: []ProjectTemplateUpgradeSelection{
			{ProjectID: "proj-1", Resolutions: map[string]string{"definition.types/bug": "template"}},
		},
	}
	if err := validateProjectTemplateUpgradeInput(valid); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	badRes := definitionbiz.ProjectTemplateUpgradeInput{
		TemplateRevision: 2,
		Projects: []ProjectTemplateUpgradeSelection{
			{ProjectID: "proj-1", Resolutions: map[string]string{"definition.types/bug": "invalid"}},
		},
	}
	if err := validateProjectTemplateUpgradeInput(badRes); err == nil {
		t.Fatal("expected invalid resolution error")
	}
}

func TestNormalizeWorkItemTypeReuseInputAndRetryExhaustion(t *testing.T) {
	input := definitionbiz.CreateWorkItemTypeReuseInput{
		SourceProjectID: "  proj-src ",
		SourceTypeID:    "bug",
	}
	if err := normalizeWorkItemTypeReuseInput(&input); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if input.SourceProjectID != "proj-src" {
		t.Fatalf("expected trimmed SourceProjectID, got %q", input.SourceProjectID)
	}
	both := definitionbiz.CreateWorkItemTypeReuseInput{SourceProjectID: "p1", SourceTemplateID: "t1", SourceTypeID: "bug"}
	if err := normalizeWorkItemTypeReuseInput(&both); err == nil {
		t.Fatal("expected error when both source project and source template are set")
	}

	v7, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	if err := checkWorkItemTypeReuseID(v7.String()); err != nil {
		t.Fatalf("expected valid UUIDv7, got %v", err)
	}
	if err := checkWorkItemTypeReuseID(uuid.NewString()); err == nil {
		t.Fatal("expected UUIDv4 to be rejected")
	}

	item := workItemTypeReuseState{consecutiveFailures: maxWorkItemTypeReuseFailures - 1}
	next := failedWorkItemTypeReuseAttempt(item)
	if !next.SyncStopped || next.State != "blocked" || next.IssueCode != "work_item_type_reuse_retry_exhausted" {
		t.Fatalf("unexpected retry exhaustion state: %+v", next)
	}
}

func TestProjectDefinitionConfirmationAndItemIDs(t *testing.T) {
	if got := projectDefinitionConfirmation("m1", ""); got != "" {
		t.Fatalf("expected empty confirmation, got %q", got)
	}
	confirm := projectDefinitionConfirmation("m1", strings.Repeat("a", 64))
	if len(confirm) != 64 {
		t.Fatalf("expected 64-hex confirmation digest, got %q", confirm)
	}
	if !validTemplatePublicationItemID("todo/done") || validTemplatePublicationItemID("todo/bad id") {
		t.Fatal("unexpected validTemplatePublicationItemID behavior")
	}
}
