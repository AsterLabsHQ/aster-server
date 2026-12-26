package model

import "slices"

const (
	MaxMutedNotificationProjects = 200
	MaxEmailNotificationKinds    = 50
	EmailModeOff                 = "off"
	EmailModeInstant             = "instant"
	EmailModeDaily               = "daily"
	DefaultEmailTimeZone         = "Asia/Shanghai"
	DefaultEmailDailyHour        = 9
)

// EmailNotificationPreferences control outbound e-mail delivery of unread
// inbox notices. Empty Kinds means every kind that the member has not muted.
type EmailNotificationPreferences struct {
	Mode      string   `json:"mode"`
	Kinds     []string `json:"kinds"`
	TimeZone  string   `json:"timeZone"`
	DailyHour int      `json:"dailyHour"`
	Address   string   `json:"address,omitempty"`
}

// DefaultEmailNotificationPreferences returns the default off configuration.
func DefaultEmailNotificationPreferences() EmailNotificationPreferences {
	return EmailNotificationPreferences{
		Mode:      EmailModeOff,
		Kinds:     []string{},
		TimeZone:  DefaultEmailTimeZone,
		DailyHour: DefaultEmailDailyHour,
	}
}

type EmailNotificationPreferencesInput struct {
	Mode      string   `json:"mode"`
	Kinds     []string `json:"kinds,omitempty"`
	TimeZone  *string  `json:"timeZone,omitempty"`
	DailyHour *int     `json:"dailyHour,omitempty"`
}

// MemberNotificationPreferences mute inbox notifications and configure e-mail
// delivery. A kind that is new to the product is not muted.
type MemberNotificationPreferences struct {
	Revision        int64                        `json:"revision"`
	MutedKinds      []string                     `json:"mutedKinds"`
	MutedProjectIDs []string                     `json:"mutedProjectIds"`
	Email           EmailNotificationPreferences `json:"email"`
}

type UpdateMemberNotificationPreferencesInput struct {
	ExpectedRevision int64                              `json:"expectedRevision"`
	MutedKinds       []string                           `json:"mutedKinds"`
	MutedProjectIDs  []string                           `json:"mutedProjectIds"`
	Email            *EmailNotificationPreferencesInput `json:"email,omitempty"`
}

// Direct requests and discussions bypass project mutes in the inbox and mail.
func ProjectMuteExemptKinds() []string {
	return []string{CommentMentionKind, CommentReplyKind, string(SpaceAccessReviewNotification), string(ProjectAccessReviewNotification), AgentQuestionKind}
}

func MutableNotificationKind(kind string) bool {
	return ValidMemberNotificationKind(kind) && (kind == CommentReplyKind || !slices.Contains(ProjectMuteExemptKinds(), kind))
}
