package authzread

import (
	"errors"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

func TestProjectMembershipRequiresOrdinaryMember(t *testing.T) {
	agent, _ := authz.NewMemberSubject("tenant", "agent")
	human, _ := authz.NewMemberSubject("tenant", "human")
	run, _ := authz.NewAgentDelegatedSubject(agent, human, "project", "run", 1)
	runtime, _ := authz.NewRuntimeSubject("tenant", "runtime")
	for _, subject := range []authz.Subject{runtime, run} {
		if ids, err := ActivePermissionGroupIDs(t.Context(), nil, subject, "project", "space"); err != nil || len(ids) != 0 {
			t.Errorf("ordinary groups for %v: %v, %v", subject.Kind(), ids, err)
		}
		if match, err := MatchesPermissionGroup(t.Context(), nil, subject, "project", "space", []string{"group"}, true); err != nil || match {
			t.Errorf("ordinary group match for %v: %t, %v", subject.Kind(), match, err)
		}
		for _, write := range []bool{false, true} {
			if _, _, err := ProjectRoleAccess(t.Context(), nil, subject, "project", write); !errors.Is(err, authz.ErrSubjectNotAllowed) {
				t.Errorf("project role accepted %v, write=%v: %v", subject.Kind(), write, err)
			}
			if _, _, _, err := ProjectRoleAccessWithProject(t.Context(), nil, subject, "project", write); !errors.Is(err, authz.ErrSubjectNotAllowed) {
				t.Errorf("project summary accepted %v, write=%v: %v", subject.Kind(), write, err)
			}
		}
	}
}
