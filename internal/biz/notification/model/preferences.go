package model

import (
	"slices"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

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
	return []string{CommentMentionKind, CommentReplyKind, string(SpaceAccessReviewNotification), AgentQuestionKind}
}

func MutableNotificationKind(kind string) bool {
	return ValidMemberNotificationKind(kind) && !slices.Contains(ProjectMuteExemptKinds(), kind)
}

func invalidPreferences(message string) error {
	return errs.Invalid("invalid_notification_preferences", message)
}

// Public requests must supply distinct entries before normalization.
func (input UpdateMemberNotificationPreferencesInput) ValidateLists() error {
	if input.MutedKinds == nil || input.MutedProjectIDs == nil {
		return invalidPreferences("须提供两份完整的静音清单")
	}
	if !validate.ValidDefinitionIDs(input.MutedKinds, len(MemberNotificationKinds())) {
		return invalidPreferences("静音通知类型须有效且不能重复")
	}
	for _, kind := range input.MutedKinds {
		if !MutableNotificationKind(kind) {
			return invalidPreferences("只能静音可关闭的通知类型")
		}
	}
	if !validate.ValidDefinitionIDs(input.MutedProjectIDs, MaxMutedNotificationProjects) {
		return invalidPreferences("静音项目最多支持 200 个有效且不重复的项目标识")
	}
	if input.Email != nil {
		if !validate.ValidDefinitionIDs(input.Email.Kinds, MaxEmailNotificationKinds) {
			return invalidPreferences("邮件通知最多支持 50 个有效且不重复的通知类型")
		}
		for _, kind := range input.Email.Kinds {
			if !ValidMemberNotificationKind(kind) {
				return invalidPreferences("邮件通知只能选择有效的通知类型")
			}
		}
	}
	return nil
}

// Internal callers may combine lists from several sources. Store one sorted set.
func (input UpdateMemberNotificationPreferencesInput) Normalized() (UpdateMemberNotificationPreferencesInput, error) {
	if input.ExpectedRevision < 0 {
		return input, invalidPreferences("须提供当前修订号")
	}
	sortedSet := func(values []string) []string {
		values = slices.Clone(values)
		slices.Sort(values)
		return slices.Compact(values)
	}
	input.MutedKinds = sortedSet(input.MutedKinds)
	input.MutedProjectIDs = sortedSet(input.MutedProjectIDs)
	if input.Email != nil {
		email := *input.Email
		switch email.Mode {
		case EmailModeOff, EmailModeInstant, EmailModeDaily:
		default:
			return input, invalidPreferences("邮件通知模式须为 off、instant 或 daily")
		}
		if len(email.Kinds) > MaxEmailNotificationKinds {
			return input, invalidPreferences("邮件通知类型数量超出限制")
		}
		email.Kinds = validate.SliceOrEmpty(sortedSet(email.Kinds))
		if email.TimeZone != nil {
			zone := strings.TrimSpace(*email.TimeZone)
			if !ValidEmailTimeZone(zone) {
				return input, invalidPreferences("邮件通知时区须为有效的 IANA 时区")
			}
			email.TimeZone = &zone
		}
		if email.DailyHour != nil {
			hour := *email.DailyHour
			if hour < 0 || hour > 23 {
				return input, invalidPreferences("每日邮件汇总小时须为 0 至 23")
			}
			email.DailyHour = &hour
		}
		input.Email = &email
	}
	return input, input.ValidateLists()
}

func ValidEmailTimeZone(name string) bool {
	if name == "" || name == "Local" || name == "posixrules" || len(name) > 128 ||
		strings.HasPrefix(name, "posix/") || strings.HasPrefix(name, "right/") {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}
