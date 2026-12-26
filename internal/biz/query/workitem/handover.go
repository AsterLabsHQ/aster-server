package workitem

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const MaxHandoverItems = 5000

type MemberHandoverPreview struct {
	AssigneeItems       int                                  `json:"assigneeItems"`
	RoleItems           int                                  `json:"roleItems"`
	NodeOwnerItems      int                                  `json:"nodeOwnerItems"`
	SoleActiveNodeItems int                                  `json:"soleActiveNodeItems"`
	HiddenItems         int                                  `json:"hiddenItems"`
	BlockedItems        int                                  `json:"blockedItems"`
	EligibleItems       int                                  `json:"eligibleItems"`
	Rejections          []workitemmodel.RecordBatchRejection `json:"rejections"`
	PreviewHash         string                               `json:"previewHash"`
}

// Bound memory even when the project is larger than a single batch.
type MemberHandoverPlan struct {
	Preview MemberHandoverPreview
	Items   []workitemmodel.WorkItemBatchItem
	input   workitemmodel.MemberHandoverInput
	config  int64
	digest  hash.Hash
}

func NewMemberHandoverPlan(actor workitemmodel.Actor, projectID string, revision int64, successorRole string, input workitemmodel.MemberHandoverInput) (*MemberHandoverPlan, error) {
	input.PreviewHash = ""
	plan := &MemberHandoverPlan{input: input, config: revision, digest: sha256.New()}
	plan.Preview.Rejections = []workitemmodel.RecordBatchRejection{}
	err := json.NewEncoder(plan.digest).Encode([]any{"member_handover", actor.TenantID(), projectID, actor.MemberID(), revision, successorRole, input})
	return plan, err
}

// Rows arrive in record ID order. Hidden identities never enter a caller's token.
func (p *MemberHandoverPlan) Add(item workitemmodel.HandoverItem) error {
	d := item.Decide(p.input)
	if !d.Assignee && !d.Roles && !d.NodeOwner {
		return nil
	}
	out := &p.Preview
	if !item.Visible {
		out.HiddenItems++
		return nil
	}
	if !item.Archived && !item.Terminated {
		if d.Assignee {
			out.AssigneeItems++
		}
		if d.Roles {
			out.RoleItems++
		}
		if d.NodeOwner {
			out.NodeOwnerItems++
		}
		if d.SoleActive {
			out.SoleActiveNodeItems++
		}
	}
	raw, err := json.Marshal([]any{p.config, item})
	if err != nil {
		return err
	}
	token := sha256.Sum256(raw)
	p.digest.Write(token[:])
	if d.Rejection != nil {
		out.BlockedItems++
		if len(out.Rejections) < MaxHandoverItems {
			out.Rejections = append(out.Rejections, workitemmodel.RecordBatchRejection{
				ID: item.ID, Code: d.Rejection.Code, Message: d.Rejection.Message,
			})
		}
		return nil
	}
	out.EligibleItems++
	if len(p.Items) < MaxHandoverItems {
		p.Items = append(p.Items, workitemmodel.WorkItemBatchItem{
			ID: item.ID, Revision: workitemmodel.WorkItemRevision(hex.EncodeToString(token[:])),
		})
	}
	return nil
}

func (p *MemberHandoverPlan) Finish() error {
	if err := json.NewEncoder(p.digest).Encode(p.Preview.HiddenItems); err != nil {
		return err
	}
	p.Preview.PreviewHash = hex.EncodeToString(p.digest.Sum(nil))
	return nil
}
