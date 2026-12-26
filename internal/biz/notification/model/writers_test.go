package model

import (
	"slices"
	"testing"
)

func TestSelectFollowerRecipients(t *testing.T) {
	followers, replies := SelectFollowerRecipients([]FollowerCandidate{
		{MemberID: "mention", Mentioned: true, ThreadAuthor: true},
		{MemberID: "mentioned-follower", Follows: true, Mentioned: true},
		{MemberID: "muted", Follows: true, FollowMuted: true},
		{MemberID: "participant", ThreadAuthor: true, Follows: true},
		{MemberID: "muted-participant", ThreadAuthor: true, FollowMuted: true},
		{MemberID: "no-replies", ThreadAuthor: true, ReplyMuted: true},
		{MemberID: "no-replies-follower", ThreadAuthor: true, Follows: true, ReplyMuted: true},
		{MemberID: "nothing", ThreadAuthor: true, Follows: true, ReplyMuted: true, FollowMuted: true},
		{MemberID: "follower", Follows: true},
	})
	if !slices.Equal(followers, []string{"no-replies-follower", "follower"}) || !slices.Equal(replies, []string{"participant", "muted-participant"}) {
		t.Fatalf("followers %v, replies %v", followers, replies)
	}
}
