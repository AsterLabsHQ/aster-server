package model

import (
	"fmt"
	"slices"
	"testing"
	_ "time/tzdata"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestNotificationRequestLists(t *testing.T) {
	input := UpdateMemberNotificationPreferencesInput{
		MutedKinds:      []string{"followed_work_item"},
		MutedProjectIDs: []string{"project"},
		Email:           &EmailNotificationPreferencesInput{Mode: EmailModeInstant, Kinds: []string{CommentReplyKind}},
	}
	if err := input.ValidateLists(); err != nil {
		t.Fatalf("valid lists rejected: %v", err)
	}
	for _, modify := range []func(*UpdateMemberNotificationPreferencesInput){
		func(p *UpdateMemberNotificationPreferencesInput) {
			p.MutedKinds = append(p.MutedKinds, p.MutedKinds[0])
		},
		func(p *UpdateMemberNotificationPreferencesInput) {
			p.MutedProjectIDs = append(p.MutedProjectIDs, p.MutedProjectIDs[0])
		},
		func(p *UpdateMemberNotificationPreferencesInput) {
			p.Email = &EmailNotificationPreferencesInput{Mode: EmailModeInstant, Kinds: []string{CommentReplyKind, CommentReplyKind}}
		},
	} {
		candidate := input
		modify(&candidate)
		if err := candidate.ValidateLists(); !errs.HasCode(err, "invalid_notification_preferences") {
			t.Errorf("accepted duplicate preference entries: %+v", candidate)
		}
	}
}

func TestMutedNotificationsAcceptOnlyKindsThatMayWait(t *testing.T) {
	update := func(kinds, projects []string) error {
		_, err := UpdateMemberNotificationPreferencesInput{MutedKinds: kinds, MutedProjectIDs: projects}.Normalized()
		return err
	}
	got, err := UpdateMemberNotificationPreferencesInput{
		MutedKinds: []string{"work_item_due", "agent_failed", "work_item_due"}, MutedProjectIDs: []string{"b", "a", "b"},
	}.Normalized()
	if err != nil || !slices.Equal(got.MutedKinds, []string{"agent_failed", "work_item_due"}) || !slices.Equal(got.MutedProjectIDs, []string{"a", "b"}) {
		t.Fatalf("muted lists %+v, %v", got, err)
	}
	for _, kind := range []string{"comment_mention", "comment_reply", "space_access_review", "agent_question", "unknown"} {
		if err := update([]string{kind}, []string{}); !errs.HasCode(err, "invalid_notification_preferences") {
			t.Errorf("muted %s: %v", kind, err)
		}
	}
	many := make([]string, MaxMutedNotificationProjects+1)
	for i := range many {
		many[i] = fmt.Sprintf("project-%d", i)
	}
	for _, projects := range [][]string{nil, {"bad id"}, many} {
		if err := update([]string{}, projects); !errs.HasCode(err, "invalid_notification_preferences") {
			t.Errorf("muted %d projects: %v", len(projects), err)
		}
	}
}

func TestEmailNotificationPreferencesValidation(t *testing.T) {
	strPtr := func(s string) *string { return &s }
	intPtr := func(v int) *int { return &v }
	checkInvalid := func(name string, email *EmailNotificationPreferencesInput) {
		t.Helper()
		_, err := UpdateMemberNotificationPreferencesInput{
			ExpectedRevision: 0,
			MutedKinds:       []string{},
			MutedProjectIDs:  []string{},
			Email:            email,
		}.Normalized()
		if !errs.HasCode(err, "invalid_notification_preferences") {
			t.Errorf("%s: got %v, want invalid_notification_preferences", name, err)
		}
	}
	checkInvalid("oversized list", &EmailNotificationPreferencesInput{Mode: "instant", Kinds: slices.Repeat([]string{"comment_reply"}, MaxEmailNotificationKinds+1)})
	checkInvalid("bad mode", &EmailNotificationPreferencesInput{Mode: "weekly"})
	checkInvalid("empty mode", &EmailNotificationPreferencesInput{Mode: ""})
	checkInvalid("bad kind", &EmailNotificationPreferencesInput{Mode: "instant", Kinds: []string{"unknown_kind"}})
	checkInvalid("empty tz", &EmailNotificationPreferencesInput{Mode: "daily", TimeZone: strPtr("")})
	checkInvalid("local tz", &EmailNotificationPreferencesInput{Mode: "daily", TimeZone: strPtr("Local")})
	checkInvalid("posix tz", &EmailNotificationPreferencesInput{Mode: "daily", TimeZone: strPtr("posix/UTC")})
	checkInvalid("unknown tz", &EmailNotificationPreferencesInput{Mode: "daily", TimeZone: strPtr("Mars/Olympus")})
	checkInvalid("negative hour", &EmailNotificationPreferencesInput{Mode: "daily", DailyHour: intPtr(-1)})
	checkInvalid("hour 24", &EmailNotificationPreferencesInput{Mode: "daily", DailyHour: intPtr(24)})

	validated, err := UpdateMemberNotificationPreferencesInput{
		ExpectedRevision: 0,
		MutedKinds:       []string{},
		MutedProjectIDs:  []string{},
		Email: &EmailNotificationPreferencesInput{
			Mode:      "daily",
			Kinds:     []string{"work_item_due", "comment_mention", "work_item_due", "comment_reply"},
			TimeZone:  strPtr(" Asia/Shanghai "),
			DailyHour: intPtr(0),
		},
	}.Normalized()
	if err != nil || validated.Email == nil || !slices.Equal(validated.Email.Kinds, []string{"comment_mention", "comment_reply", "work_item_due"}) ||
		validated.Email.TimeZone == nil || *validated.Email.TimeZone != "Asia/Shanghai" || validated.Email.DailyHour == nil || *validated.Email.DailyHour != 0 {
		t.Fatalf("valid email preferences rejected: %+v, %v", validated, err)
	}
}
