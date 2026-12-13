package authz

import (
	"errors"
	"testing"
)

func TestMetricAuthorizationContextsKeepCallerAndContainerSeparate(t *testing.T) {
	tx := new(struct{})
	member, err := NewMemberSubject("metric-tenant", "metric-member")
	if err != nil {
		t.Fatal(err)
	}
	installation, err := NewInstallationSubject("metric-tenant", "metric-app", "metric-installation")
	if err != nil {
		t.Fatal(err)
	}
	project := "metric-project"
	space := "metric-space"

	t.Run("installation project board", func(t *testing.T) {
		authorization, err := NewProjectContext(tx, installation, installation.TenantID(), project, "metric_board.read")
		if err != nil {
			t.Fatal(err)
		}
		if authorization.Transaction() != tx || authorization.ProjectID() != project || authorization.SpaceID() != "" ||
			authorization.Subject() != installation || authorization.Permission().InstallationScope != "work_items:read" {
			t.Fatalf("incorrect project board authorization: %+v", authorization)
		}
	})

	t.Run("member space board", func(t *testing.T) {
		authorization, err := NewSpaceContext(tx, member, member.TenantID(), space, "metric_board.read_space")
		if err != nil {
			t.Fatal(err)
		}
		if authorization.SpaceID() != space || authorization.ProjectID() != "" || authorization.Subject() != member {
			t.Fatalf("incorrect member space board authorization: %+v", authorization)
		}
	})

	for _, test := range []struct {
		name string
		call func() (Context[struct{}], error)
		want error
	}{
		{"project permission at space", func() (Context[struct{}], error) {
			return NewSpaceContext(tx, installation, installation.TenantID(), space, "metric_board.read")
		}, ErrInvalidContext},
		{"public installation at member space board", func() (Context[struct{}], error) {
			return NewSpaceContext(tx, installation, installation.TenantID(), space, "metric_board.read_space")
		}, ErrSubjectNotAllowed},
		{"member as digest installation", func() (Context[struct{}], error) {
			return NewSpaceContext(tx, member, member.TenantID(), space, "metric_digest.read_space_board")
		}, ErrSubjectNotAllowed},
		{"installation at Panorama settings", func() (Context[struct{}], error) {
			return NewSpaceContext(tx, installation, installation.TenantID(), space, "panorama_view.edit")
		}, ErrSubjectNotAllowed},
		{"member as installation saved host", func() (Context[struct{}], error) {
			return NewTenantContext(tx, member, member.TenantID(), "metric_chart.read_panorama_host")
		}, ErrSubjectNotAllowed},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := test.call()
			if !errors.Is(err, test.want) {
				t.Fatalf("authorization error = %v, want %v", err, test.want)
			}
		})
	}
}
