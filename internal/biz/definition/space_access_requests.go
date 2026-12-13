package definition

import "time"

type SpaceAccessRequest struct {
	ID                string     `json:"id"`
	ApplicantMemberID string     `json:"applicantMemberId"`
	Reason            string     `json:"reason"`
	Status            string     `json:"status"`
	ReplacesRequestID string     `json:"replacesRequestId,omitempty"`
	DecidedByMemberID string     `json:"decidedByMemberId,omitempty"`
	CreatedAt         time.Time  `json:"createdAt"`
	DecidedAt         *time.Time `json:"decidedAt,omitempty"`
}

type SubmitSpaceAccessRequestInput struct {
	Reason            string `json:"reason"`
	ReplacesRequestID string `json:"replacesRequestId,omitempty"`
}

type DecideSpaceAccessRequestInput struct {
	Decision string `json:"decision"`
}
