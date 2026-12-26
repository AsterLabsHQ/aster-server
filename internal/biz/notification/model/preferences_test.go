package model

import (
	"slices"
	"testing"
)

func TestCommentNotificationMutes(t *testing.T) {
	exempt := ProjectMuteExemptKinds()
	for _, kind := range []string{CommentMentionKind, CommentReplyKind} {
		if !ValidMemberNotificationKind(kind) || MutableNotificationKind(kind) || !slices.Contains(exempt, kind) {
			t.Errorf("expected %s to bypass both kind and project mutes", kind)
		}
	}
	if !MutableNotificationKind("followed_work_item") || slices.Contains(exempt, "followed_work_item") {
		t.Error("ordinary follower notifications must still respect mutes")
	}
}
