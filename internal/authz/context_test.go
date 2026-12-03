package authz

import (
	"database/sql"
	"errors"
	"testing"
)

func TestContextBindsPermissionToTransactionAndExactTarget(t *testing.T) {
	tx := new(sql.Tx)
	member, err := NewMemberSubject("tenant-a", "member-a")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := NewInstallationSubject("tenant-a", "app-a", "installation-a")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		build      func() (Context, error)
		permission string
		subject    Subject
		space      string
		project    string
	}{
		{"platform", func() (Context, error) {
			return NewPlatformContext(tx, member, "platform.manage")
		}, "platform.manage", member, "", ""},
		{"tenant", func() (Context, error) {
			return NewTenantContext(tx, member, "tenant-a", "member_notification.acknowledge")
		}, "member_notification.acknowledge", member, "", ""},
		{"space", func() (Context, error) {
			return NewSpaceContext(tx, member, "tenant-a", "space-a", "notification_channel.manage")
		}, "notification_channel.manage", member, "space-a", ""},
		{"project", func() (Context, error) {
			return NewProjectContext(tx, installation, "tenant-a", "project-a", "event_feed.read")
		}, "event_feed.read", installation, "", "project-a"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			scope, err := test.build()
			if err != nil {
				t.Fatal(err)
			}
			if scope.Transaction() != tx || scope.Subject() != test.subject || scope.TenantID() != "tenant-a" ||
				scope.SpaceID() != test.space || scope.ProjectID() != test.project || scope.Permission().ID() != test.permission {
				t.Fatalf("authorization context lost its exact coordinates: %+v", scope)
			}
		})
	}

	deny := func(err, want error) {
		t.Helper()
		if !errors.Is(err, want) {
			t.Fatalf("authorization context error = %v, want %v", err, want)
		}
	}
	_, err = NewTenantContext(tx, member, "tenant-b", "member_notification.read")
	deny(err, ErrInvalidContext)
	_, err = NewTenantContext(tx, member, "tenant-a", "platform.manage")
	deny(err, ErrInvalidContext)
	_, err = NewPlatformContext(tx, member, "tenant.manage")
	deny(err, ErrInvalidContext)
	_, err = NewPlatformContext(tx, installation, "platform.manage")
	deny(err, ErrSubjectNotAllowed)
	_, err = NewSpaceContext(tx, member, "tenant-a", "", "notification_channel.manage")
	deny(err, ErrInvalidContext)
	_, err = NewTenantContext(tx, member, "tenant-a", "notification_channel.manage")
	deny(err, ErrInvalidContext)
	_, err = NewProjectContext(tx, member, "tenant-a", "space-a", "notification_channel.manage")
	deny(err, ErrInvalidContext)
	_, err = NewSpaceContext(tx, member, "tenant-a", "project-a", "event_feed.read")
	deny(err, ErrInvalidContext)
	_, err = NewTenantContext(nil, member, "tenant-a", "member_notification.read")
	deny(err, ErrInvalidContext)
	_, err = NewTenantContext(tx, installation, "tenant-a", "member_notification.read")
	deny(err, ErrSubjectNotAllowed)
	_, err = NewProjectContext(tx, installation, "tenant-a", "project-a", "notification_channel.list_choices")
	deny(err, ErrSubjectNotAllowed)
	_, err = NewProjectContext(tx, member, "tenant-a", "project-a", "webhook_delivery.send")
	deny(err, ErrInvalidContext)
}
