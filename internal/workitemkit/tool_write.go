package workitemkit

import "encoding/json"

// ToolEdge is the exact project-approved submit transition of a pinned flow.
type ToolEdge struct {
	TypeID             string `json:"typeId"`
	FlowKey            string `json:"flowKey"`
	FlowConfigRevision int64  `json:"flowConfigRevision"`
	From               string `json:"from"`
	To                 string `json:"to"`
}

// ReviewEdge checks whether the pinned flow permits this nonterminal review
// transition. Callers bind the exact project, flow version and approved edge.
func ReviewEdge(flow RecordFlowSnapshot, edge ToolEdge) bool {
	if flow.NodeFlow != nil || edge.From == edge.To {
		return false
	}
	var from, to bool
	for _, status := range flow.Statuses {
		if status.ID == edge.From {
			from = (status.Category == "todo" || status.Category == "in_progress") && !status.ArchiveOnEnter
		}
		if status.ID == edge.To {
			to = status.Category == "in_progress" && !status.ArchiveOnEnter
		}
	}
	for _, transition := range flow.Transitions {
		if transition.From == edge.From && transition.To == edge.To {
			return from && to
		}
	}
	return false
}

type ToolWriteInput struct {
	Tool             string
	Body             string
	Values           map[string]json.RawMessage
	To               string
	Form             map[string]json.RawMessage
	WorkItemRevision string
}
