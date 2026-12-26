package workitem

import (
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

func TestMemberHandoverPlan(t *testing.T) {
	subject, err := authz.NewMemberSubject("tenant", "admin")
	if err != nil {
		t.Fatal(err)
	}
	actor := workitemmodel.Actor{Subject: subject}
	in := workitemmodel.MemberHandoverInput{MemberID: "from", SuccessorID: "to", Kinds: []string{"assignee", "roles", "nodeOwners"}}
	visible := workitemmodel.HandoverItem{
		ID: "a", Revision: 10, Visible: true, Assigned: true, HasRole: true, CanOwnNode: true,
		Nodes: []workitemmodel.HandoverNode{
			{ID: "start", Chosen: true, State: "completed", Mode: "direct"},
			{ID: "build", Chosen: true, State: "active", Mode: "direct", OtherOwner: true},
			{ID: "review", Chosen: true, State: "active", Mode: "direct"},
		},
	}
	blocked := workitemmodel.HandoverItem{ID: "b", Assigned: true, Visible: true, Frozen: true}
	archived := workitemmodel.HandoverItem{ID: "d", Assigned: true, HasRole: true, Visible: true, Archived: true}
	terminated := workitemmodel.HandoverItem{ID: "e", Assigned: true, Visible: true, Terminated: true}
	hidden := workitemmodel.HandoverItem{ID: "c", Assigned: true, Terminated: true}
	plan := func(project string, input workitemmodel.MemberHandoverInput, items ...workitemmodel.HandoverItem) *MemberHandoverPlan {
		t.Helper()
		p, err := NewMemberHandoverPlan(actor, project, 3, "editor", input)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if err := p.Add(item); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.Finish(); err != nil {
			t.Fatal(err)
		}
		return p
	}
	result := plan("project", in, visible, blocked, archived, terminated, hidden)
	out := result.Preview
	if out.AssigneeItems != 2 || out.RoleItems != 1 || out.NodeOwnerItems != 1 || out.SoleActiveNodeItems != 1 ||
		out.HiddenItems != 1 || out.BlockedItems != 3 || out.EligibleItems != 1 ||
		len(out.Rejections) != 3 || out.Rejections[0].ID != "b" || out.Rejections[0].Code != "record_frozen" ||
		out.Rejections[1].ID != "d" || out.Rejections[1].Code != "record_archived" ||
		out.Rejections[2].ID != "e" || out.Rejections[2].Code != "record_terminated" ||
		len(result.Items) != 1 || result.Items[0].ID != "a" || !result.Items[0].Revision.Valid() {
		t.Fatalf("unexpected projection %+v, items %+v", out, result.Items)
	}
	hidden.ID, hidden.Revision, hidden.Terminated = "different", 1234, false
	in.PreviewHash = out.PreviewHash
	if replay := plan("project", in, visible, blocked, archived, terminated, hidden); replay.Preview.PreviewHash != out.PreviewHash {
		t.Fatal("hidden content or the submitted hash affected confirmation")
	}
	changed := visible
	changed.Revision++
	other := in
	other.SuccessorID = "someone"
	for name, p := range map[string]*MemberHandoverPlan{
		"revision":     plan("project", in, changed, blocked, archived, terminated, hidden),
		"hidden count": plan("project", in, visible, blocked, archived, terminated),
		"successor":    plan("project", other, visible, blocked, archived, terminated, hidden),
		"project":      plan("other", in, visible, blocked, archived, terminated, hidden),
	} {
		if p.Preview.PreviewHash == out.PreviewHash {
			t.Errorf("confirmation ignored %s", name)
		}
	}
}

func TestMemberHandoverPlanLimit(t *testing.T) {
	input := workitemmodel.MemberHandoverInput{Kinds: []string{"assignee"}}
	p, err := NewMemberHandoverPlan(workitemmodel.Actor{}, "project", 1, "editor", input)
	if err != nil {
		t.Fatal(err)
	}
	for i := range MaxHandoverItems + 1 {
		if err := p.Add(workitemmodel.HandoverItem{ID: strconv.Itoa(i), Visible: true, Assigned: true}); err != nil {
			t.Fatal(err)
		}
	}
	if p.Preview.EligibleItems != MaxHandoverItems+1 || len(p.Items) != MaxHandoverItems || p.Items[0].ID != "0" {
		t.Fatalf("queued %d items for %d candidates", len(p.Items), p.Preview.EligibleItems)
	}
}
