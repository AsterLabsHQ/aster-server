package model

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestRecordMoveInput(t *testing.T) {
	const id = "01961409-0ed9-720a-a02a-100000000001"
	input := RecordMoveInput{TargetProjectID: "to"}
	if err := input.Validate("from", id); err != nil || !input.CopyComments() {
		t.Fatalf("default move: %v", err)
	}
	if err := input.Validate("to", id); !errs.HasCode(err, "invalid_move_target_project") {
		t.Fatalf("same project: %v", err)
	}
	if err := input.Validate("from", "invalid"); !errs.HasCode(err, "invalid_record_id") {
		t.Fatalf("invalid record: %v", err)
	}
	input.FieldMapping = []RecordTypeChangeFieldMapping{
		{SourceFieldID: "a", TargetFieldID: "x"},
		{SourceFieldID: "b", TargetFieldID: "x"},
	}
	if err := input.Validate("from", id); !errs.HasCode(err, moveInvalidFieldMappingCode) {
		t.Fatalf("duplicate target: %v", err)
	}
	input.FieldMapping = nil
	option := RecordMoveOptionMapping{SourceFieldID: "priority", SourceOptionID: "high", TargetOptionID: "p1"}
	input.OptionMapping = []RecordMoveOptionMapping{option, option}
	if err := input.Validate("from", id); !errs.HasCode(err, moveInvalidOptionMappingCode) {
		t.Fatalf("duplicate option: %v", err)
	}
	input.OptionMapping = make([]RecordMoveOptionMapping, 501)
	if err := input.Validate("from", id); !errs.HasCode(err, moveInvalidOptionMappingCode) {
		t.Fatalf("too many options: %v", err)
	}
	rev := WorkItemRevision(strings.Repeat("a", 64))
	for _, hash := range []string{"", strings.Repeat("0", 63), strings.Repeat("A", 64), strings.Repeat("z", 64)} {
		if err := ValidateMoveProof(rev, hash, "key"); !errs.HasCode(err, "invalid_record_move_preview") {
			t.Fatalf("invalid proof %q: %v", hash, err)
		}
	}
	if err := ValidateMoveProof("", string(rev), "key"); !errs.HasCode(err, "invalid_revision") {
		t.Fatalf("invalid revision: %v", err)
	}
	if err := ValidateMoveProof(rev, string(rev), ""); err != nil {
		t.Fatalf("omitted key: %v", err)
	}
	for _, key := range []string{"bad key", strings.Repeat("a", 129)} {
		if err := ValidateMoveProof(rev, string(rev), key); !errs.HasCode(err, "invalid_idempotency_key") {
			t.Fatalf("invalid key %q: %v", key, err)
		}
	}
}

func TestRequireMoveProjects(t *testing.T) {
	if err := RequireMoveProjects(true, true, 3, 1); err != nil {
		t.Fatal(err)
	}
	for _, source := range []bool{false, true} {
		if err := RequireMoveProjects(source, !source, 1, 1); !errs.HasCode(err, "project_read_only") {
			t.Fatalf("one read-only project: %v", err)
		}
	}
	for _, rev := range []int64{0, 1} {
		if err := RequireMoveProjects(true, true, rev, 1-rev); !errs.HasCode(err, "project_unpublished") {
			t.Fatalf("one unpublished project: %v", err)
		}
	}
}

func TestMoveTargetAndSourceBlockers(t *testing.T) {
	source := configmodel.ProjectWorkItemType{ID: "original", Key: "task"}
	def := configmodel.ProjectDefinition{Types: []configmodel.ProjectWorkItemType{
		{ID: "old", Key: source.Key, Disabled: true},
		{ID: "current", Key: source.Key},
	}}
	target := (RecordMoveInput{}).TargetKind(source, def)
	if target.ID != "current" {
		t.Fatalf("automatic match: %+v", target)
	}
	for _, tc := range []struct {
		id, want string
	}{
		{"missing", "record_move_target_type_missing"},
		{"old", "record_move_target_type_disabled"},
	} {
		kind := (RecordMoveInput{TypeID: tc.id}).TargetKind(source, def)
		preview := NewRecordMovePreview(Record{}, source, kind, MoveSourceState{})
		if len(preview.Blockers) != 1 || preview.Blockers[0].Code != tc.want || preview.PreviewHash != "" {
			t.Fatalf("target %q: %+v", tc.id, preview)
		}
	}
	before := Record{Termination: &RecordTermination{}, Freeze: &RecordFreeze{}, OwnerID: "parent"}
	state := MoveSourceState{HasActiveChildren: true}
	p := NewRecordMovePreview(before, source, target, state)
	if len(p.Blockers) != 2 || p.Blockers[0].Code != "record_move_terminated" || p.Blockers[1].Code != "record_move_blocked" {
		t.Fatalf("termination precedence or hidden dependency: %+v", p)
	}
	state.Admin = true
	p = NewRecordMovePreview(before, source, target, state)
	if len(p.Blockers) != 3 || p.Blockers[1].Code != "record_move_subtask" || p.Blockers[2].Code != "record_move_has_active_subtasks" {
		t.Fatalf("administrator blockers: %+v", p)
	}
}

func TestMoveFieldAccessAndCreation(t *testing.T) {
	fields := map[string]configmodel.Field{"public": {ID: "public"}, "secret": {ID: "secret"}}
	input := RecordMoveInput{FieldMapping: []RecordTypeChangeFieldMapping{{SourceFieldID: "src", TargetFieldID: "secret"}}}
	if _, err := input.WritableFields(fields, nil, nil); !errs.HasCode(err, moveInvalidFieldMappingCode) {
		t.Fatalf("hidden mapping: %v", err)
	}
	if _, err := input.WritableFields(fields, map[string]bool{"secret": true}, nil); !errs.HasCode(err, "field_write_forbidden") {
		t.Fatalf("read-only mapping: %v", err)
	}

	cfg := RecordCopyContext{
		Definition: configmodel.ProjectDefinition{
			Fields: []configmodel.ProjectField{{ID: "public", Kind: "text"}, {ID: "secret", Kind: "text"}},
			Roles:  []configmodel.ProjectRoleDefinition{{ID: "dest", Key: "owner"}},
		},
		Kind: configmodel.ProjectWorkItemType{
			ID: "story", RoleIDs: []string{"dest"},
			FieldBindings: []configmodel.ProjectFieldBinding{
				{FieldID: "public", DefaultValue: json.RawMessage(`"default"`), Required: true},
				{FieldID: "secret", Required: true},
			},
		},
		Admin:               true,
		ActiveMembers:       map[string]bool{"a": true, "b": true},
		ActiveBusinessLines: map[string]string{"line": "routing"},
	}
	minutes := 60
	before := Record{
		Title: "标题", BusinessLineID: "line", WorkflowID: "previous", Schedule: &Schedule{EstimateMinutes: &minutes},
		AssigneeIDs:     []string{"a", "left"},
		RoleDefinitions: []configmodel.ProjectRoleDefinition{{ID: "src", Key: "owner", Multiple: true}},
		RoleAssignments: map[string][]string{"src": {"left", "b", "a"}},
	}
	plan := MoveFieldPlan{Values: map[string]json.RawMessage{}, DroppedMemberIDs: []string{"left"}}
	p := NewRecordMovePreview(before, configmodel.ProjectWorkItemType{}, cfg.Kind, MoveSourceState{})
	create := p.PlanCreation(before, cfg, plan, nil, nil, true)
	if !slices.Equal(create.RoleAssignments["dest"], []string{"b"}) || !slices.Equal(create.AssigneeIDs, []string{"a"}) ||
		!slices.Equal(p.DroppedMemberIDs, []string{"left"}) || create.BusinessLineID != "line" || create.WorkflowID != "" ||
		create.Schedule == nil || create.Schedule.EstimateMinutes == &minutes || *create.Schedule.EstimateMinutes != minutes {
		t.Fatalf("mapped creation: %+v, %+v", create, p)
	}
	if !slices.Equal(p.MissingFieldIDs, []string{"secret"}) || len(create.Values) != 0 {
		t.Fatalf("defaults should be applied by creation: %+v, %+v", create, p)
	}
	cfg.Admin = false
	p = NewRecordMovePreview(before, configmodel.ProjectWorkItemType{}, cfg.Kind, MoveSourceState{})
	create = p.PlanCreation(before, cfg, plan, nil, map[string]bool{"public": true}, false)
	if create.BusinessLineID != "" || create.RoleAssignments != nil || len(p.MissingFieldIDs) != 0 ||
		len(p.Blockers) != 1 || p.Blockers[0].Code != "record_move_blocked" {
		t.Fatalf("restricted creation: %+v, %+v", create, p)
	}
}

func TestMovePreviewProofAndReplay(t *testing.T) {
	facts := MovePreviewFacts{
		TenantID: "tenant", MemberID: "member", SourceProjectID: "from", SourceID: "record",
		SourceConfigRev: 1, TargetConfigRev: 1, SourceRevision: WorkItemRevision(strings.Repeat("1", 64)),
		Request:  RecordMoveInput{TargetProjectID: "to"},
		Creation: CreateWorkItemInput{TypeID: "target", Title: "标题"},
	}
	var p RecordMovePreview
	if err := p.Seal(facts); err != nil || !p.CanMove || p.RequireProof(p.PreviewHash) != nil {
		t.Fatalf("seal: %+v, %v", p, err)
	}
	hash := p.PreviewHash
	if err := ValidateMoveProof(facts.SourceRevision, hash, "key"); err != nil {
		t.Fatal(err)
	}
	digest := func(input RecordMoveInput) [32]byte {
		sum, err := input.RequestDigest(facts.SourceID, facts.SourceRevision, hash)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	original := digest(facts.Request)
	include := true
	facts.Request.IncludeComments = &include
	if err := p.Seal(facts); err != nil || p.PreviewHash != hash || digest(facts.Request) != original {
		t.Fatalf("explicit default changed proof or receipt: %v", err)
	}
	include = false
	if digest(facts.Request) == original {
		t.Fatal("different comment choice replayed")
	}
	include = true
	for _, change := range []func(*MovePreviewFacts){
		func(f *MovePreviewFacts) { f.TargetConfigRev++ },
		func(f *MovePreviewFacts) { f.SourceRevision = "changed" },
		func(f *MovePreviewFacts) { f.MemberID = "other" },
		func(f *MovePreviewFacts) { f.Request.TargetProjectID = "elsewhere" },
		func(f *MovePreviewFacts) { f.Comments = []MoveCommentRevision{{ID: "comment", Revision: 2}} },
		func(f *MovePreviewFacts) { f.Roles = map[string][]string{"owner": {"other"}} },
	} {
		changed := facts
		change(&changed)
		if err := p.Seal(changed); err != nil || !errs.HasCode(p.RequireProof(hash), "stale_record_move_preview") {
			t.Fatalf("changed facts accepted: %+v, %v", changed, err)
		}
	}
	if err := p.CheckCreation(errs.Invalid("create_form_required_role", "请分配人员")); err != nil {
		t.Fatal(err)
	}
	if err := p.Seal(facts); err != nil || p.CanMove || p.PreviewHash != "" || !errs.HasCode(p.RequireProof(hash), "stale_record_move_preview") {
		t.Fatalf("blocked proof: %+v, %v", p, err)
	}
	failure := errors.New("read failed")
	if err := p.CheckCreation(failure); err != failure {
		t.Fatalf("masked creation failure: %v", err)
	}
	for _, code := range []string{moveInvalidFieldMappingCode, moveInvalidOptionMappingCode} {
		if err := MoveRecheckError(errs.Invalid(code, "映射已失效")); !errs.HasCode(err, "stale_record_move_preview") {
			t.Fatalf("stale mapping: %v", err)
		}
	}
	denied := errs.Forbidden("field_write_forbidden", "字段不可写")
	if MoveRecheckError(denied) != denied || MoveRecheckError(failure) != failure {
		t.Fatal("recheck masked permission or storage failure")
	}
}

func TestMoveFollowersAndMentions(t *testing.T) {
	active := map[string]bool{"self": true, "other": true}
	ids := []string{"self", "other", "left"}
	if got := MoveFollowers(ids, active, "self", false); !slices.Equal(got, []string{"self"}) {
		t.Fatalf("editor subscribed another member: %v", got)
	}
	if got := MoveFollowers(ids, active, "self", true); !slices.Equal(got, ids[:2]) {
		t.Fatalf("admin followers: %v", got)
	}
	comments := []RecordComment{
		{ID: "root", Deleted: true, Revision: 2},
		{ID: "reply", ParentCommentID: "root", Revision: 1, MentionMemberIDs: ids},
	}
	revisions := MoveCommentRevisions(comments, active)
	if !revisions[0].Deleted || revisions[1].ParentCommentID != "root" ||
		!slices.Equal(revisions[1].MentionMemberIDs, ids[:2]) || comments[1].MentionMemberIDs[2] != "left" {
		t.Fatalf("thread proof: %+v", revisions)
	}
}

func TestSelectMoveComments(t *testing.T) {
	newest := make([]RecordComment, MaxMoveComments)
	for i := range newest {
		newest[i] = RecordComment{ID: strconv.Itoa(i), ParentCommentID: "root"}
	}
	newest = append(newest, RecordComment{ID: "root", Deleted: true})
	selected, omitted := SelectMoveComments(newest, MaxMoveComments)
	if len(selected) != MaxMoveComments || omitted != 1 || selected[0].ID != "root" ||
		selected[1].ID != strconv.Itoa(MaxMoveComments-2) || selected[len(selected)-1].ID != "0" {
		t.Fatalf("root reservation, newest replies or ordering failed: selected=%d omitted=%d", len(selected), omitted)
	}

	for i := range newest[:MaxMoveComments] {
		newest[i].ParentCommentID = ""
	}
	newest[MaxMoveComments-1].ParentCommentID = "root"
	selected, omitted = SelectMoveComments(newest, MaxMoveComments+3)
	if len(selected) != MaxMoveComments-1 || omitted != 4 || selected[0].ID != strconv.Itoa(MaxMoveComments-2) {
		t.Fatalf("copied a partial thread: selected=%d omitted=%d", len(selected), omitted)
	}

	selected, omitted = SelectMoveComments([]RecordComment{
		{ID: "reply", ParentCommentID: "root"}, {ID: "orphan", ParentCommentID: "missing"},
		{ID: "other"}, {ID: "deleted", Deleted: true}, {ID: "root"},
	}, 4)
	if len(selected) != 3 || omitted != 1 || selected[0].ID != "root" || selected[1].ID != "other" || selected[2].ID != "reply" {
		t.Fatalf("expected two live roots and a reply, got %+v, omitted=%d", selected, omitted)
	}
}
