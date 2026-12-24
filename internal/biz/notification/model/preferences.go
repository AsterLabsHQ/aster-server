package model

import "slices"

const MaxMutedNotificationProjects = 200

// MemberNotificationPreferences mute inbox notifications. A kind that is new to
// the product is not muted.
type MemberNotificationPreferences struct {
	Revision        int64    `json:"revision"`
	MutedKinds      []string `json:"mutedKinds"`
	MutedProjectIDs []string `json:"mutedProjectIds"`
}

type UpdateMemberNotificationPreferencesInput struct {
	ExpectedRevision int64    `json:"expectedRevision"`
	MutedKinds       []string `json:"mutedKinds"`
	MutedProjectIDs  []string `json:"mutedProjectIds"`
}

// MutableNotificationKind reports whether a member may mute a kind. The others
// wait for this member, so a muted project does not stop them either.
func MutableNotificationKind(kind string) bool {
	return slices.Contains(MemberNotificationKinds(), kind) &&
		kind != "comment_mention" && kind != "space_access_review" && kind != AgentQuestionKind
}
