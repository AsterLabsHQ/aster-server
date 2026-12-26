package model

import (
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestMemberHandoverInput(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant", "owner")
	if err != nil {
		t.Fatal(err)
	}
	actor := Actor{Subject: subject}
	in := MemberHandoverInput{MemberID: "old", SuccessorID: "new", TypeIDs: []string{"story", "bug"}}
	got, err := in.Normalize(actor, false)
	if err != nil || !slices.Equal(got.Kinds, []string{"assignee", "nodeOwners", "roles"}) ||
		!slices.Equal(got.TypeIDs, []string{"bug", "story"}) || in.TypeIDs[0] != "story" {
		t.Fatalf("normalization changed the selection: %+v, %v", got, err)
	}
	got.PreviewHash = strings.Repeat("a", 64)
	if _, err := got.Normalize(actor, true); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Normalize(Actor{SystemTenantID: "tenant"}, false); !errs.HasCode(err, "application_operation_forbidden") {
		t.Fatalf("system actor admitted: %v", err)
	}
	for _, tc := range []struct {
		name   string
		edit   func(*MemberHandoverInput)
		create bool
		code   string
	}{
		{"same member", func(v *MemberHandoverInput) { v.SuccessorID = v.MemberID }, false, "invalid_handover_members"},
		{"no source", func(v *MemberHandoverInput) { v.MemberID = "" }, false, "invalid_handover_members"},
		{"empty kinds", func(v *MemberHandoverInput) { v.Kinds = []string{} }, false, "invalid_handover_kinds"},
		{"duplicate kind", func(v *MemberHandoverInput) { v.Kinds = []string{"roles", "roles"} }, false, "invalid_handover_kinds"},
		{"other kind", func(v *MemberHandoverInput) { v.Kinds = []string{"comments"} }, false, "invalid_handover_kinds"},
		{"empty types", func(v *MemberHandoverInput) { v.TypeIDs = []string{} }, false, "invalid_handover_types"},
		{"duplicate type", func(v *MemberHandoverInput) { v.TypeIDs = []string{"bug", "bug"} }, false, "invalid_handover_types"},
		{"hash on preview", func(v *MemberHandoverInput) { v.PreviewHash = got.PreviewHash }, false, "invalid_handover_hash"},
		{"no hash", func(*MemberHandoverInput) {}, true, "invalid_handover_hash"},
		{"noncanonical hash", func(v *MemberHandoverInput) { v.PreviewHash = strings.Repeat("B", 64) }, true, "invalid_handover_hash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := in
			tc.edit(&invalid)
			if _, err := invalid.Normalize(actor, tc.create); !errs.HasCode(err, tc.code) {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
		})
	}
}

func TestHandoverDecision(t *testing.T) {
	all := []string{HandoverAssignee, HandoverRoles, HandoverNodeOwners}
	base := HandoverItem{Assigned: true, HasRole: true, CanOwnNode: true, Visible: true}
	node := HandoverNode{ID: "review", Mode: NodeAssigneeModeRoleScope, SourceRole: true, State: NodeActive, Chosen: true}
	base.Nodes = []HandoverNode{node}
	for _, tc := range []struct {
		name  string
		kinds []string
		edit  func(*HandoverItem)
		code  string
	}{
		{"combined", all, nil, ""},
		{"role scope", []string{HandoverNodeOwners}, nil, "handover_role_required"},
		{"preserve eligible choice", []string{HandoverRoles}, nil, "handover_node_required"},
		{"ordinary only", []string{HandoverAssignee}, nil, ""},
		{"already in scope", []string{HandoverNodeOwners}, func(i *HandoverItem) { i.Nodes[0].SuccessorRole = true }, ""},
		{"viewer", all, func(i *HandoverItem) { i.CanOwnNode = false }, "invalid_node_assignee"},
		{"inactive co-owner", all, func(i *HandoverItem) { i.Nodes[0].IneligiblePeer = true }, "invalid_node_assignee"},
		{"inactive role", all, func(i *HandoverItem) { i.InvalidRole = true }, "invalid_record_role"},
		{"linked role", all, func(i *HandoverItem) {
			i.Nodes[0].Chosen, i.Nodes[0].Mode, i.CanOwnNode = false, NodeAssigneeModeRoleLinked, false
		}, "handover_role_forbidden"},
		{"legacy empty mode linked role", all, func(i *HandoverItem) {
			i.Nodes[0].Chosen, i.Nodes[0].Mode, i.CanOwnNode = false, "", false
		}, "handover_role_forbidden"},
		{"chosen automatic node", all, func(i *HandoverItem) {
			i.Nodes[0].Mode, i.Nodes[0].Automatic = NodeAssigneeModeDirect, true
		}, "node_assignees_edit_forbidden"},
		{"inactive co-assignee", all, func(i *HandoverItem) { i.InactiveAssignee = true }, "invalid_assignee"},
		{"inactive role co-member", all, func(i *HandoverItem) { i.InactiveRoleMember = true }, "invalid_role_member"},
		{"completed node ignored", []string{HandoverNodeOwners}, func(i *HandoverItem) {
			i.Nodes[0].State, i.CanOwnNode = NodeCompleted, false
		}, ""},
		{"frozen", all, func(i *HandoverItem) { i.Frozen = true }, "record_frozen"},
		{"terminated", all, func(i *HandoverItem) { i.Terminated = true }, "record_terminated"},
		{"archived", all, func(i *HandoverItem) { i.Archived = true }, "record_archived"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := base
			item.Nodes = slices.Clone(base.Nodes)
			if tc.edit != nil {
				tc.edit(&item)
			}
			d := item.Decide(MemberHandoverInput{Kinds: tc.kinds})
			if tc.code == "" && d.Rejection != nil || tc.code != "" && (d.Rejection == nil || d.Rejection.Code != tc.code) {
				t.Fatalf("rejection %v, want %q", d.Rejection, tc.code)
			}
		})
	}
	linkedSole := HandoverItem{
		HasRole: true, CanOwnNode: true, Visible: true,
		Nodes: []HandoverNode{{ID: "review", Mode: "", SourceRole: true, State: NodeActive}},
	}
	if d := linkedSole.Decide(MemberHandoverInput{Kinds: []string{HandoverRoles}}); !d.Roles || !d.SoleActive || d.NodeOwner || d.Rejection != nil {
		t.Fatalf("legacy role-linked sole active = %+v", d)
	}
	linkedSole.Nodes[0].OtherOwner = true
	if d := linkedSole.Decide(MemberHandoverInput{Kinds: []string{HandoverRoles}}); d.SoleActive || d.Rejection != nil {
		t.Fatalf("co-owned role-linked active = %+v", d)
	}
}
