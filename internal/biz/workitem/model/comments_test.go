package model

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestNormalizeRecordCommentBodyAndMentions(t *testing.T) {
	input := []string{"zhou", "chen"}
	body, mentions, err := NormalizeCommentContent("author", "  hello world\nsecond line  ", input, nil)
	if err != nil || body != "hello world\nsecond line" || !slices.Equal(mentions, []string{"chen", "zhou"}) || input[0] != "zhou" {
		t.Fatalf("normalized comment = (%q, %v, %v), input = %v", body, mentions, err, input)
	}
	full := strings.Repeat("字", 5333) + "!"
	if got, err := NormalizeRecordCommentBody(" \t" + full + "\n"); err != nil || got != full {
		t.Fatalf("valid 16000-byte comment rejected: %v", err)
	}
	for _, invalid := range []string{"", " \t\n ", "a\x00b", "\xff", full + "!"} {
		_, _, err := NormalizeCommentContent("author", invalid, nil, nil)
		if problem, ok := errs.As(err); !ok || problem.Status != errs.StatusBadRequest || problem.Code != "invalid_record_comment_body" {
			t.Fatalf("invalid body of length %d returned %v", len(invalid), err)
		}
	}
	ids := make([]string, 21)
	for i := range ids {
		ids[i] = fmt.Sprintf("member-%d", i)
	}
	if err := ValidateRecordCommentMentionIDs("author", ids[:20]); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]string{{"author"}, {"chen", "chen"}, {"invalid id"}, ids} {
		_, _, err := NormalizeCommentContent("author", "text", invalid, nil)
		if problem, ok := errs.As(err); !ok || problem.Status != errs.StatusBadRequest || problem.Code != "invalid_record_comment_mentions" {
			t.Fatalf("invalid mentions %v returned %v", invalid, err)
		}
	}
	for _, ids := range [][]string{nil, {}} {
		_, got, err := NormalizeCommentContent("author", "text", ids, nil)
		if err != nil || (got == nil) != (ids == nil) {
			t.Fatalf("presence changed for %#v: %#v, %v", ids, got, err)
		}
	}
}

func TestCommentParentFilesAndReactions(t *testing.T) {
	const parent = "01961409-0ed9-720a-a02a-100000000001"
	const uuidV4 = "59ab53bd-c262-4beb-84c1-029115a1a74f"
	if err := ValidateCommentParent(parent, false); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "invalid", uuidV4, strings.ToUpper(parent), "00000000-0000-0000-0000-000000000000"} {
		if err := ValidateCommentParent(id, false); !errs.HasCode(err, "invalid_comment_parent") {
			t.Fatalf("invalid parent %q returned %v", id, err)
		}
	}
	if err := ValidateCommentParent(parent, true); !errs.HasCode(err, "invalid_comment_parent") {
		t.Fatalf("top-level and parent filter returned %v", err)
	}
	files := make([]string, 11)
	for i := range files {
		files[i] = fmt.Sprintf("01961409-0ed9-720a-a02a-%012d", i)
	}
	if err := ValidateRecordCommentFileIDs(files[:10]); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range [][]string{files, {uuidV4}, {strings.ToUpper(files[0])}, {files[0], files[0]}} {
		_, _, err := NormalizeCommentContent("author", "text", nil, invalid)
		if !errs.HasCode(err, "invalid_record_comment_files") {
			t.Fatalf("invalid files %v returned %v", invalid, err)
		}
	}
	for _, key := range []string{"thumbs_up", "thumbs_down", "heart", "laugh", "celebrate", "confused", "eyes", "rocket"} {
		if !ValidRecordCommentReactionKey(key) || ValidRecordCommentReactionKey(strings.ToUpper(key)) {
			t.Fatalf("wrong reaction spelling for %q", key)
		}
	}
	if ValidRecordCommentReactionKey("") || ValidRecordCommentReactionKey("other") || MaxCommentReactionMembers != 20 {
		t.Fatal("unexpected reaction key or preview size")
	}
}

func TestCommentRequestDigest(t *testing.T) {
	body, mentions, err := NormalizeCommentContent("author", " text ", []string{"zoe", "amy"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	input := CreateRecordCommentInput{Body: body, MentionMemberIDs: mentions}
	root := sha256.Sum256([]byte("item\x00text\x00amy\x00zoe\x00\x00\x00"))
	if input.RequestDigest("item") != root {
		t.Fatal("root comment digest must include normalized mentions and empty parent and files")
	}
	input.FileIDs = []string{}
	if input.RequestDigest("item") != root {
		t.Fatal("omitted and empty files must match on creation")
	}
	input.ParentCommentID = "root"
	parent := input.RequestDigest("item")
	input.FileIDs = []string{"first", "second"}
	files := input.RequestDigest("item")
	slices.Reverse(input.FileIDs)
	if parent == root || files == parent || files == input.RequestDigest("item") || input.RequestDigest("other") == input.RequestDigest("item") {
		t.Fatal("receipt must distinguish parent, ordered uploads and item")
	}
}

func TestCommentEditAndDeletion(t *testing.T) {
	if RequireCommentWritable(false) != nil || !errs.HasCode(RequireCommentWritable(true), "record_archived") {
		t.Fatal("wrong archive restriction")
	}
	current := RecordComment{AuthorMemberID: "author", Revision: 2}
	for _, test := range []struct {
		member          string
		admin, deleting bool
		revision        int64
		want            string
	}{
		{"author", false, false, 2, ""},
		{"author", false, true, 2, ""},
		{"peer", false, true, 1, "record_comment_forbidden"},
		{"peer", true, false, 2, "record_comment_forbidden"},
		{"peer", true, true, 2, ""},
		{"peer", true, true, 1, "stale_revision"},
		{"author", false, false, 1, "stale_revision"},
	} {
		err := current.RequireChange(test.member, test.admin, test.deleting, test.revision)
		if (test.want == "" && err != nil) || (test.want != "" && !errs.HasCode(err, test.want)) {
			t.Fatalf("%+v returned %v", test, err)
		}
	}
}

func TestCommentEditPlan(t *testing.T) {
	current := RecordComment{Body: "text", MentionMemberIDs: []string{"amy", "zoe"}, Files: []RecordCommentFile{{ID: "b"}, {ID: "a"}}}
	input := UpdateRecordCommentInput{Body: current.Body}
	if edit := current.PlanEdit(input); edit.Changed() || !slices.Equal(edit.Mentions, current.MentionMemberIDs) || edit.Files.IDs != nil {
		t.Fatalf("omission changed the comment: %+v", edit)
	}
	input.MentionMemberIDs = []string{"amy", "zoe"}
	input.FileIDs = []string{"b", "a"}
	if current.PlanEdit(input).Changed() {
		t.Fatal("a no-op must not increment revision")
	}
	input.FileIDs = []string{"a", "b"}
	if edit := current.PlanEdit(input); !edit.Changed() || !slices.Equal(edit.Files.IDs, input.FileIDs) || len(edit.Files.Changes) != 0 {
		t.Fatalf("reordering must retain claims: %+v", edit)
	}
	input.FileIDs = []string{"c", "a"}
	input.MentionMemberIDs = []string{"amy", "bob"}
	edit := current.PlanEdit(input)
	if !edit.Changed() || edit.BodyChanged || !slices.Equal(edit.AddedMentions, []string{"bob"}) || !slices.Equal(edit.RemovedMentions, []string{"zoe"}) ||
		!slices.Equal(edit.Files.Changes, []CommentFileChange{{ID: "b"}, {ID: "c", Claim: true}}) {
		t.Fatalf("replacement changed unrelated data: %+v", edit)
	}
	input.Body, input.MentionMemberIDs, input.FileIDs = "edited", []string{}, []string{}
	edit = current.PlanEdit(input)
	if !edit.Changed() || !edit.BodyChanged || edit.Mentions == nil || len(edit.Mentions) != 0 || !slices.Equal(edit.RemovedMentions, current.MentionMemberIDs) ||
		edit.Files.IDs == nil || len(edit.Files.IDs) != 0 || !slices.Equal(edit.Files.Changes, []CommentFileChange{{ID: "a"}, {ID: "b"}}) {
		t.Fatalf("clearing must release each upload in a stable order: %+v", edit)
	}
}
