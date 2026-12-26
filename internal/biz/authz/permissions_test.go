package authz

import (
	"errors"
	"testing"
)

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
	for _, id := range []string{"record_preset.read", "record_preset.write", "comment.read", "comment.write"} {
		scope, err := NewProjectContext(tx, member, "tenant", "project", id)
		if err != nil || scope.ProjectID() != "project" || scope.Permission().Subjects != Member {
			t.Fatalf("%s: %+v, %v", id, scope, err)
		}
		if _, err := NewProjectContext(tx, app, "tenant", "project", id); !errors.Is(err, ErrSubjectNotAllowed) {
			t.Fatalf("application %s: %v", id, err)
		}
	}
}
