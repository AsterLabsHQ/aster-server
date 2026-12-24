package definition

import "time"

type SpaceAccessRequest struct {
	ID                string     `json:"id"`
	ApplicantMemberID string     `json:"applicantMemberId"`
	ApplicantName     string     `json:"applicantName"`
	Reason            string     `json:"reason"`
	Status            string     `json:"status"`
	ReplacesRequestID string     `json:"replacesRequestId,omitempty"`
	DecidedByMemberID string     `json:"decidedByMemberId,omitempty"`
	DecidedByName     string     `json:"decidedByName,omitempty"`
	CreatedAt         time.Time  `json:"createdAt"`
	DecidedAt         *time.Time `json:"decidedAt,omitempty"`
}

// SpaceAccessAvailability tells an organization member what they can do at the
// address of a space before they are a member of it.
type SpaceAccessAvailability struct {
	SpaceName        string `json:"spaceName"`
	Member           bool   `json:"member"`
	CanRequest       bool   `json:"canRequest"`
	PendingRequestID string `json:"pendingRequestId,omitempty"`
}

type SubmitSpaceAccessRequestInput struct {
	Reason            string `json:"reason"`
	ReplacesRequestID string `json:"replacesRequestId,omitempty"`
}

type DecideSpaceAccessRequestInput struct {
	Decision string `json:"decision"`
}
