package authz

import (
	"database/sql"
	"errors"
	"testing"
)

func TestRuntimePermissionBoundary(t *testing.T) {
	runtime, _ := NewRuntimeSubject("tenant", "runtime")
	want := map[string]bool{
		"agent_runtime.register": true, "agent_runtime.heartbeat": true, "agent_runtime.claim": true,
		"agent_runtime.execute": true, "agent_runtime.inspect": true,
		"agent_runtime.report": true, "agent_runtime.stop": true,
	}
	for _, permission := range Permissions() {
		if permission.Subjects&Runtime == 0 {
			continue
		}
		if permission.Subjects != Runtime || !want[permission.ID()] {
			t.Errorf("unexpected runtime permission %s (%v)", permission.ID(), permission.Subjects.Names())
		}
		if _, err := NewTenantContext(new(sql.Tx), runtime, "tenant", permission.ID()); err != nil {
			t.Errorf("%s: %v", permission.ID(), err)
		}
		delete(want, permission.ID())
	}
	if len(want) != 0 {
		t.Errorf("missing runtime permissions: %v", want)
	}
}

func TestRunPermissionBoundary(t *testing.T) {
	agent, _ := NewMemberSubject("tenant", "agent")
	human, _ := NewMemberSubject("tenant", "human")
	run, _ := NewAgentDelegatedSubject(agent, human, "project", "run", 1)
	want := map[string]bool{
		"agent_run.ask": true, "agent_run.record_read": true, "agent_run.record_search": true,
		"agent_run.comment_add": true, "agent_run.record_patch": true,
	}
	for _, p := range Permissions() {
		if p.Subjects&AgentDelegated == 0 {
			continue
		}
		if p.Subjects != AgentDelegated || !want[p.ID()] {
			t.Errorf("unexpected delegated permission %s", p.ID())
		}
		delete(want, p.ID())
		if _, err := NewProjectContext(new(sql.Tx), run, "tenant", "project", p.ID()); err != nil {
			t.Errorf("%s: %v", p.ID(), err)
		}
		if _, err := NewProjectContext(new(sql.Tx), run, "tenant", "other", p.ID()); !errors.Is(err, ErrSubjectNotAllowed) {
			t.Errorf("%s outside run project: %v", p.ID(), err)
		}
		if _, err := NewProjectContext(new(sql.Tx), agent, "tenant", "project", p.ID()); !errors.Is(err, ErrSubjectNotAllowed) {
			t.Errorf("%s without delegation: %v", p.ID(), err)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing delegated permissions: %v", want)
	}
}

func TestAgentSubjectCoordinates(t *testing.T) {
	runtime, err := NewRuntimeSubject("tenant", "runtime")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.Kind() != Runtime || runtime.TenantID() != "tenant" || runtime.RuntimeID() != "runtime" ||
		runtime.MemberID() != "" || runtime.RepresentedMemberID() != "" || runtime.ProjectID() != "" ||
		runtime.RunID() != "" || runtime.Attempt() != 0 || runtime.InstallationID() != "" || runtime.ApplicationID() != "" {
		t.Fatalf("runtime coordinates: %+v", runtime)
	}
	agent, _ := NewMemberSubject("tenant", "agent")
	human, _ := NewMemberSubject("tenant", "human")
	run, err := NewAgentDelegatedSubject(agent, human, "project", "run", 2)
	if err != nil {
		t.Fatal(err)
	}
	if run.Kind() != AgentDelegated || run.TenantID() != "tenant" || run.MemberID() != "agent" ||
		run.RepresentedMemberID() != "human" || run.ProjectID() != "project" || run.RunID() != "run" ||
		run.Attempt() != 2 || run.RuntimeID() != "" || run.InstallationID() != "" || run.ApplicationID() != "" {
		t.Fatalf("run coordinates: %+v", run)
	}
	for _, ids := range [][2]string{{"", "runtime"}, {"tenant", ""}, {"tenant", " runtime"}} {
		if got, err := NewRuntimeSubject(ids[0], ids[1]); got != (Subject{}) || !errors.Is(err, ErrInvalidSubject) {
			t.Errorf("invalid runtime from %q: %+v, %v", ids, got, err)
		}
	}
	foreign, _ := NewMemberSubject("foreign", "human")
	install, _ := NewInstallationSubject("tenant", "app", "install")
	delegated, _ := NewDelegatedSubject(install, human)
	for _, tc := range []struct {
		agent, represented Subject
		project, run       string
		attempt            int
	}{
		{Subject{}, human, "project", "run", 1},
		{agent, Subject{}, "project", "run", 1},
		{agent, agent, "project", "run", 1},
		{agent, foreign, "project", "run", 1},
		{runtime, human, "project", "run", 1},
		{agent, install, "project", "run", 1},
		{delegated, human, "project", "run", 1},
		{agent, run, "project", "run", 1},
		{agent, human, "", "run", 1},
		{agent, human, "project", "", 1},
		{agent, human, "project", "run ", 1},
		{agent, human, "project", "run", 0},
		{agent, human, "project", "run", -1},
	} {
		got, err := NewAgentDelegatedSubject(tc.agent, tc.represented, tc.project, tc.run, tc.attempt)
		if got != (Subject{}) || !errors.Is(err, ErrInvalidSubject) {
			t.Errorf("invalid delegation from %+v: %+v, %v", tc, got, err)
		}
	}
}
