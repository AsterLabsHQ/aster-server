package panorama

import (
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
)

func TestTeamWorkloadPolicyExplicitMemberRead(t *testing.T) {
	ctx := t.Context()
	member, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	admin := readAccess{subject: member, admin: true}
	workload := panoramaRecordWorkloadSchedule{}
	if allowed, err := workload.allowsTeamWorkload(ctx, admin); err != nil || allowed {
		t.Fatalf("omitted team workload policy granted admin access: %v, %v", allowed, err)
	}
	workload.teamRule = &actionRule{}
	if allowed, err := workload.allowsTeamWorkload(ctx, admin); err != nil || !allowed {
		t.Fatalf("explicit admin-only team workload policy denied admin access: %v, %v", allowed, err)
	}
	app, err := authz.NewInstallationSubject("tenant", "application", "installation")
	if err != nil {
		t.Fatal(err)
	}
	if allowed, err := workload.allowsTeamWorkload(ctx, readAccess{subject: app, admin: true}); err != nil || allowed {
		t.Fatalf("application could evaluate a team workload grant: %v, %v", allowed, err)
	}

	policy := configmodel.WorkItemActionPolicy{TeamWorkload: &configmodel.WorkItemActionRule{Applications: true}}
	if err := configengine.ValidateWorkItemActionPolicy(&policy); err == nil {
		t.Fatal("team workload policy accepts application grants")
	}
	policy.TeamWorkload = &configmodel.WorkItemActionRule{RoleIDs: []string{"reviewer"}}
	if err := configengine.ValidateWorkItemActionPolicyBindings(&policy, nil); err == nil {
		t.Fatal("team workload policy accepts a role unbound to the type")
	}
	if err := configengine.ValidateWorkItemActionPolicyBindings(&policy, map[string]bool{"reviewer": true}); err != nil {
		t.Fatal(err)
	}
}
