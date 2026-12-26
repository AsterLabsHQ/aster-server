package model

import (
	"crypto/sha256"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const (
	MaxRecordCommentBodyBytes = 16000
	MaxRecordCommentMentions  = 20
	MaxRecordCommentFiles     = 10
	MaxCommentReactionMembers = 20
)

// Older comments can have UUIDs issued before the switch to UUIDv7.
func ValidRecordCommentID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func ValidRecordCommentReactionKey(key string) bool {
	switch key {
	case "thumbs_up", "thumbs_down", "heart", "laugh", "celebrate", "confused", "eyes", "rocket":
		return true
	}
	return false
}

func ValidateCommentParent(parentID string, topLevel bool) error {
	if topLevel || !ValidRecordCommentID(parentID) {
		return InvalidCommentParent()
	}
	return nil
}

func InvalidCommentParent() error {
	return errs.Invalid("invalid_comment_parent", "请选择此工作项下有效的一级评论")
}

func ValidateRecordCommentFileIDs(ids []string) error {
	if !validate.ValidDefinitionIDs(ids, MaxRecordCommentFiles) || slices.ContainsFunc(ids, func(id string) bool {
		return !platformid.IsValidUUIDv7(id)
	}) {
		return errs.Invalid("invalid_record_comment_files", "评论最多可添加 10 个不同的有效附件")
	}
	return nil
}

func ValidateRecordCommentMentionIDs(memberID string, ids []string) error {
	if !validate.ValidDefinitionIDs(ids, MaxRecordCommentMentions) || slices.Contains(ids, memberID) {
		return errs.Invalid("invalid_record_comment_mentions", "最多可提及 20 位不同成员，且不能提及自己")
	}
	return nil
}

func NormalizeRecordCommentBody(value string) (string, error) {
	body := strings.TrimSpace(value)
	if body == "" || len(body) > MaxRecordCommentBodyBytes || !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
		return "", errs.Invalid("invalid_record_comment_body", "评论须包含正文，且最多 16000 个 UTF-8 字节")
	}
	return body, nil
}

func NormalizeCommentContent(memberID, body string, mentions, files []string) (string, []string, error) {
	body, err := NormalizeRecordCommentBody(body)
	if err != nil {
		return "", nil, err
	}
	if err := ValidateRecordCommentMentionIDs(memberID, mentions); err != nil {
		return "", nil, err
	}
	if err := ValidateRecordCommentFileIDs(files); err != nil {
		return "", nil, err
	}
	// An omitted list must stay nil so edits preserve existing mentions.
	order := slices.Clone(mentions)
	slices.Sort(order)
	return body, order, nil
}

func (input CreateRecordCommentInput) RequestDigest(recordID string) [sha256.Size]byte {
	// Keep pre-thread receipts valid. Only mentions are unordered.
	payload := recordID + "\x00" + input.Body + "\x00" + strings.Join(input.MentionMemberIDs, "\x00")
	if input.ParentCommentID != "" || len(input.FileIDs) > 0 {
		payload += "\x00\x00" + input.ParentCommentID + "\x00" + strings.Join(input.FileIDs, "\x00")
	}
	return sha256.Sum256([]byte(payload))
}

// Discussion remains open on frozen and terminated items.
func RequireCommentWritable(archived bool) error {
	if archived {
		return errs.Conflict("record_archived", "已归档的工作项仅可查看评论")
	}
	return nil
}

func (current RecordComment) RequireChange(memberID string, admin, deleting bool, revision int64) error {
	if !current.allowsChange(memberID, admin, deleting) {
		return errs.Forbidden("record_comment_forbidden", "当前成员没有操作此评论的权限")
	}
	if current.Revision != revision {
		return StaleRecordCommentRevision()
	}
	return nil
}

func (current RecordComment) allowsChange(memberID string, admin, deleting bool) bool {
	return memberID != "" && (current.AuthorMemberID == memberID || deleting && admin)
}

const (
	RecordCommentUpdate = "update"
	RecordCommentDelete = "delete"
	// RecordCommentLatestReplies is how many replies a list shows below a root.
	RecordCommentLatestReplies = 3
)

// AllowedActions tells a reader which commands RequireChange would accept.
func (current RecordComment) AllowedActions(memberID string, admin, archived bool) []string {
	actions := []string{}
	if current.Deleted || RequireCommentWritable(archived) != nil {
		return actions
	}
	if current.allowsChange(memberID, admin, false) {
		actions = append(actions, RecordCommentUpdate)
	}
	if current.allowsChange(memberID, admin, true) {
		actions = append(actions, RecordCommentDelete)
	}
	return actions
}

func StaleRecordCommentRevision() error {
	return errs.Conflict("stale_revision", "评论已更新，请刷新后重试")
}

type CommentEdit struct {
	BodyChanged     bool
	Mentions        []string
	AddedMentions   []string
	RemovedMentions []string
	Files           CommentFilePlan
}

func (edit CommentEdit) Changed() bool {
	return edit.BodyChanged || len(edit.AddedMentions) > 0 || len(edit.RemovedMentions) > 0 || edit.Files.IDs != nil
}

func (current RecordComment) PlanEdit(input UpdateRecordCommentInput) CommentEdit {
	edit := CommentEdit{
		BodyChanged: current.Body != input.Body,
		Mentions:    current.MentionMemberIDs,
		Files:       PlanCommentFiles(current.Files, input.FileIDs),
	}
	if input.MentionMemberIDs != nil {
		edit.Mentions = input.MentionMemberIDs
		edit.AddedMentions = commentDifference(edit.Mentions, current.MentionMemberIDs)
		edit.RemovedMentions = commentDifference(current.MentionMemberIDs, edit.Mentions)
	}
	return edit
}

func commentDifference(ids, excluded []string) []string {
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(excluded, id) })
}

type CommentFilePlan struct {
	IDs     []string
	Changes []CommentFileChange
}

type CommentFileChange struct {
	ID    string
	Claim bool
}

func PlanCommentFiles(current []RecordCommentFile, ids []string) CommentFilePlan {
	if ids == nil {
		return CommentFilePlan{}
	}
	previous := make([]string, len(current))
	for i, file := range current {
		previous[i] = file.ID
	}
	if slices.Equal(previous, ids) {
		return CommentFilePlan{}
	}
	// Reordering leaves claims intact. Lock changed uploads in a consistent order.
	plan := CommentFilePlan{IDs: ids}
	changes := slices.Concat(commentDifference(previous, ids), commentDifference(ids, previous))
	slices.Sort(changes)
	for _, id := range changes {
		plan.Changes = append(plan.Changes, CommentFileChange{ID: id, Claim: slices.Contains(ids, id)})
	}
	return plan
}
