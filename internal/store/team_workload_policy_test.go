package store

import "testing"

func TestTeamWorkloadPolicyExplicitMemberRead(t *testing.T) {
	ctx := t.Context()
	admin := recordAccess{actor: Principal{MemberID: "member"}, admin: true}
	action := recordActionAccess{}
	record := Record{}
	if allowed, err := action.allowsExplicitMemberRead(ctx, admin, record, action.policy.TeamWorkload); err != nil || allowed {
		t.Fatalf("omitted team workload policy granted admin access: %v, %v", allowed, err)
	}
	action.policy.TeamWorkload = &WorkItemActionRule{}
	if allowed, err := action.allowsExplicitMemberRead(ctx, admin, record, action.policy.TeamWorkload); err != nil || !allowed {
		t.Fatalf("explicit admin-only team workload policy denied admin access: %v, %v", allowed, err)
	}
	app := admin
	app.actor.AppID = "application"
	if allowed, err := app.allowsTeamWorkload(ctx, record); err != nil || allowed {
		t.Fatalf("application could evaluate a team workload grant: %v, %v", allowed, err)
	}
	action.policy.TeamWorkload.Applications = true
	if err := validateWorkItemActionPolicy(&action.policy); err == nil {
		t.Fatal("team workload policy accepts application grants")
	}
	action.policy.TeamWorkload = &WorkItemActionRule{RoleIDs: []string{"reviewer"}}
	if err := validateWorkItemActionPolicyBindings(&action.policy, nil); err == nil {
		t.Fatal("team workload policy accepts a role unbound to the type")
	}
	if err := validateWorkItemActionPolicyBindings(&action.policy, map[string]bool{"reviewer": true}); err != nil {
		t.Fatal(err)
	}
}

func TestTeamWorkloadPreviewRespectsRecordDenial(t *testing.T) {
	preview, err := previewRecordPermissions(t.Context(), recordAccess{}, Type{}, Record{}, "", "project_membership_required")
	if err != nil {
		t.Fatal(err)
	}
	if preview.TeamWorkload.Allowed || preview.TeamWorkload.Reason != preview.Read.Reason {
		t.Fatalf("team workload decision did not preserve record denial: %+v", preview.TeamWorkload)
	}
}
