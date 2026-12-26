package model

import "time"

type ProjectAccessRequest struct {
	ID                string     `json:"id"`
	ApplicantMemberID string     `json:"applicantMemberId"`
	ApplicantName     string     `json:"applicantName"`
	RequestedRole     string     `json:"requestedRole"`
	Reason            string     `json:"reason"`
	Status            string     `json:"status"`
	Revision          int64      `json:"revision"`
	CreatedAt         time.Time  `json:"createdAt"`
	GrantedRole       string     `json:"grantedRole,omitempty"`
	DecidedByMemberID string     `json:"decidedByMemberId,omitempty"`
	DecidedByName     string     `json:"decidedByName,omitempty"`
	DecidedAt         *time.Time `json:"decidedAt,omitempty"`
}

// Applicants must not learn the identities of project administrators.
func (r ProjectAccessRequest) ForApplicant() ProjectAccessRequest {
	r.DecidedByMemberID = ""
	r.DecidedByName = ""
	return r
}

type ProjectAccessAvailability struct {
	ProjectName      string `json:"projectName"`
	Member           bool   `json:"member"`
	CanRequest       bool   `json:"canRequest"`
	PendingRequestID string `json:"pendingRequestId,omitempty"`
}
