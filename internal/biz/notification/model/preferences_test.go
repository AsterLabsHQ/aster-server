package model

import (
	"slices"
	"testing"
)

func TestCommentNotificationMutes(t *testing.T) {
	exempt := ProjectMuteExemptKinds()
	for _, kind := range []string{CommentMentionKind, CommentReplyKind} {
		if !ValidMemberNotificationKind(kind) || MutableNotificationKind(kind) != (kind == CommentReplyKind) || !slices.Contains(exempt, kind) {
			t.Errorf("%s must bypass project mutes, and only replies can be muted by kind", kind)
		}
	}
	if !MutableNotificationKind("followed_work_item") || slices.Contains(exempt, "followed_work_item") {
		t.Error("ordinary follower notifications must still respect mutes")
	}
}

func TestProjectAccessNotificationMutes(t *testing.T) {
	review, result := string(ProjectAccessReviewNotification), string(ProjectAccessResultNotification)
	if !ValidMemberNotificationKind(review) || MutableNotificationKind(review) || !slices.Contains(ProjectMuteExemptKinds(), review) {
		t.Fatal("a project access review must bypass mutes")
	}
	if !MutableNotificationKind(result) || slices.Contains(ProjectMuteExemptKinds(), result) {
		t.Fatal("a project access result follows the applicant's preferences")
	}
}
