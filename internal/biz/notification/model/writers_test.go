package model

import (
	"slices"
	"testing"
)

func TestSelectFollowerRecipients(t *testing.T) {
	followers, replies := SelectFollowerRecipients([]FollowerCandidate{
		{MemberID: "mention", Mentioned: true, ThreadAuthor: true},
		{MemberID: "mentioned-follower", Mentioned: true},
		{MemberID: "muted", FollowMuted: true},
		{MemberID: "participant", ThreadAuthor: true},
		{MemberID: "muted-participant", ThreadAuthor: true, FollowMuted: true},
		{MemberID: "follower"},
	})
	if !slices.Equal(followers, []string{"follower"}) || !slices.Equal(replies, []string{"participant", "muted-participant"}) {
		t.Fatalf("followers %v, replies %v", followers, replies)
	}
}
