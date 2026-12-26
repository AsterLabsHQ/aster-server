package authz

import (
	"errors"
	"testing"
)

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
