package authz

import (
	"errors"
	"testing"
)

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
