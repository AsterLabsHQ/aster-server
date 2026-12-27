package authz

import (
	"errors"
	"testing"
)

func TestMetricChartPreviewPermission(t *testing.T) {
	member, err := NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	app, err := NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := NewDelegatedSubject(app, member)
	if err != nil {
		t.Fatal(err)
	}
	tx := new(struct{})
	for _, tc := range []struct {
		subject Subject
		want    error
	}{{member, nil}, {app, ErrSubjectNotAllowed}, {delegated, ErrSubjectNotAllowed}} {
		scope, err := NewTenantContext(tx, tc.subject, "tenant", "metric_chart.preview")
		if !errors.Is(err, tc.want) {
			t.Errorf("chart preview subject %v: %v", tc.subject.Kind(), err)
		}
		if err == nil && (scope.Transaction() != tx || scope.Permission().Subjects != Member || scope.Permission().InstallationScope != "" || scope.Permission().Denial != Forbid) {
			t.Errorf("unexpected preview permission: %+v", scope.Permission())
		}
	}
}

func TestProjectAccessRequestPermissions(t *testing.T) {
	member, err := NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	app, err := NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := NewDelegatedSubject(app, member)
	if err != nil {
		t.Fatal(err)
	}
	tx := new(struct{})
	for _, action := range []string{"read", "submit", "decide", "withdraw"} {
		id := "project_access_request." + action
		scope, err := NewProjectContext(tx, member, "tenant", "project", id)
		if err != nil || scope.Permission().Subjects != Member || scope.Permission().InstallationScope != "" || scope.Permission().Denial != Conceal {
			t.Fatalf("%s permission = %+v, %v", id, scope, err)
		}
		for _, subject := range []Subject{app, delegated} {
			if _, err := NewProjectContext(tx, subject, "tenant", "project", id); !errors.Is(err, ErrSubjectNotAllowed) {
				t.Errorf("%s accepted %v: %v", id, subject.Kind(), err)
			}
		}
	}
}

func TestWorkItemMovePermission(t *testing.T) {
	const id = "work_item.move"
	member, err := NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	tx := new(struct{})
	for _, project := range []string{"source", "target"} {
		scope, err := NewProjectContext(tx, member, "tenant", project, id)
		if err != nil || scope.ProjectID() != project || scope.Permission().Subjects != Member {
			t.Fatalf("move permission for %s: %+v, %v", project, scope, err)
		}
	}
	app, err := NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewProjectContext(tx, app, "tenant", "source", id); !errors.Is(err, ErrSubjectNotAllowed) {
		t.Fatalf("application move permission: %v", err)
	}
}

func TestWorkItemPresetPermissions(t *testing.T) {
	member, err := NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	app, err := NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := NewDelegatedSubject(app, member)
	if err != nil {
		t.Fatal(err)
	}
	tx := new(struct{})
	for _, action := range []string{"read", "create", "update", "delete"} {
		id := "work_item_preset." + action
		scope, err := NewProjectContext(tx, member, "tenant", "project", id)
		if err != nil || scope.Permission().Subjects != Member || scope.Permission().InstallationScope != "" {
			t.Fatalf("member permission %s = %+v, %v", id, scope, err)
		}
		for _, subject := range []Subject{app, delegated} {
			if _, err := NewProjectContext(tx, subject, "tenant", "project", id); !errors.Is(err, ErrSubjectNotAllowed) {
				t.Fatalf("%s authorized subject %v: %v", id, subject.Kind(), err)
			}
		}
	}
}

func TestMemberCollaborationPermissions(t *testing.T) {
	member, err := NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	app, err := NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	tx := new(struct{})
	for _, id := range []string{"comment.read", "comment.write"} {
		scope, err := NewProjectContext(tx, member, "tenant", "project", id)
		if err != nil || scope.ProjectID() != "project" || scope.Permission().Subjects != Member {
			t.Fatalf("%s: %+v, %v", id, scope, err)
		}
		if _, err := NewProjectContext(tx, app, "tenant", "project", id); !errors.Is(err, ErrSubjectNotAllowed) {
			t.Fatalf("application %s: %v", id, err)
		}
	}
}

func TestMemberHandoverPermissions(t *testing.T) {
	member, err := NewMemberSubject("tenant", "admin")
	if err != nil {
		t.Fatal(err)
	}
	app, err := NewInstallationSubject("tenant", "app", "installation")
	if err != nil {
		t.Fatal(err)
	}
	delegated, err := NewDelegatedSubject(app, member)
	if err != nil {
		t.Fatal(err)
	}
	tx := new(struct{})
	for _, action := range []string{"preview", "create"} {
		id := "member_handover." + action
		scope, err := NewProjectContext(tx, member, "tenant", "project", id)
		if err != nil || scope.ProjectID() != "project" || scope.Permission().Subjects != Member || scope.Permission().InstallationScope != "" {
			t.Fatalf("member permission %s = %+v, %v", id, scope, err)
		}
		for _, subject := range []Subject{app, delegated} {
			if _, err := NewProjectContext(tx, subject, "tenant", "project", id); !errors.Is(err, ErrSubjectNotAllowed) {
				t.Fatalf("%s authorized subject %v: %v", id, subject.Kind(), err)
			}
		}
	}
}
