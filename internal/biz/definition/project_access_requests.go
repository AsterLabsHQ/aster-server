package definition

import (
	"strings"
	"unicode/utf8"

	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

type ProjectAccessRequest = definitionmodel.ProjectAccessRequest
type ProjectAccessAvailability = definitionmodel.ProjectAccessAvailability

type SubmitProjectAccessRequestInput struct {
	RequestedRole string `json:"requestedRole"`
	Reason        string `json:"reason"`
}

type DecideProjectAccessRequestInput struct {
	Decision         string `json:"decision"`
	ExpectedRevision int64  `json:"expectedRevision"`
	GrantedRole      string `json:"grantedRole,omitempty"`
}

type WithdrawProjectAccessRequestInput struct {
	ExpectedRevision int64 `json:"expectedRevision"`
}

type ProjectAccessScope struct {
	SpaceID          string
	ProjectName      string
	ProjectRole      string
	SpaceRole        string
	Enabled          bool
	HasHistory       bool
	NoReviewer       bool
	PendingRequestID string
}

func (s ProjectAccessScope) Reviewer() bool {
	return s.ProjectRole == "admin" || s.SpaceRole == "admin"
}

// A closed intake still permits the applicant to follow an existing request.
func (s ProjectAccessScope) Visible() bool {
	return s.ProjectRole != "" || s.SpaceRole == "admin" || s.SpaceRole != "" && (s.HasHistory || s.Enabled && !s.NoReviewer)
}

func ProjectAccessHidden() error {
	return errs.NotFound("project_not_found", "项目不存在或无法访问")
}

func (s ProjectAccessScope) CheckSubmission() error {
	switch {
	case s.ProjectRole != "":
		return errs.Conflict("project_access_request_already_member", "当前身份已有该项目的访问权限")
	case s.SpaceRole == "" || !s.Enabled || s.NoReviewer:
		return ProjectAccessHidden()
	case s.PendingRequestID != "":
		return errs.Conflict("project_access_request_pending", "已有待审批的项目访问申请")
	}
	return nil
}

func validRequestedRole(role string) bool {
	return role == "viewer" || role == "editor"
}

func (input SubmitProjectAccessRequestInput) Normalize(key string) (SubmitProjectAccessRequestInput, error) {
	if !validate.ConfigIdentifierPattern.MatchString(key) {
		return input, errs.Invalid("invalid_idempotency_key", "请提供有效的幂等键")
	}
	input.Reason = strings.TrimSpace(input.Reason)
	if !validRequestedRole(input.RequestedRole) || !utf8.ValidString(input.Reason) ||
		strings.ContainsRune(input.Reason, 0) || utf8.RuneCountInString(input.Reason) > 500 {
		return input, errs.Invalid("invalid_project_access_request", "请选择观察者或编辑者，申请原因不得超过 500 字")
	}
	return input, nil
}

func (input SubmitProjectAccessRequestInput) Replay(existing ProjectAccessRequest) (ProjectAccessRequest, error) {
	if existing.RequestedRole != input.RequestedRole || existing.Reason != input.Reason {
		return ProjectAccessRequest{}, errs.Conflict("idempotency_conflict", "该幂等键已用于不同的访问申请")
	}
	return existing.ForApplicant(), nil
}

func StaleProjectAccessRequest() error {
	return errs.Conflict("stale_project_access_request", "待审批的项目访问申请已变更")
}

// A retry is safe only for the same actor, original revision and effective decision.
func (input DecideProjectAccessRequestInput) Decide(existing ProjectAccessRequest, reviewerID string, applicantEligible bool) (ProjectAccessRequest, error) {
	if reviewerID == existing.ApplicantMemberID {
		return ProjectAccessRequest{}, errs.Forbidden("project_access_request_self_review", "不能审批本人的项目访问申请")
	}
	if input.ExpectedRevision < 1 {
		return ProjectAccessRequest{}, errs.Invalid("invalid_revision", "请提供当前项目访问申请的修订号")
	}
	var status, role string
	switch input.Decision {
	case "approve":
		status, role = "approved", input.GrantedRole
		if role == "" {
			role = existing.RequestedRole
		}
		if !validRequestedRole(role) {
			return ProjectAccessRequest{}, errs.Invalid("invalid_project_access_request_decision", "仅批准时可授予观察者或编辑者角色")
		}
	case "reject":
		if input.GrantedRole != "" {
			return ProjectAccessRequest{}, errs.Invalid("invalid_project_access_request_decision", "仅批准时可授予观察者或编辑者角色")
		}
		status = "rejected"
	default:
		return ProjectAccessRequest{}, errs.Invalid("invalid_project_access_request_decision", "请选择批准或拒绝")
	}
	if existing.Status == status && existing.DecidedByMemberID == reviewerID && existing.GrantedRole == role &&
		input.ExpectedRevision == existing.Revision-1 {
		return existing, nil
	}
	if existing.Status != "pending" || existing.Revision != input.ExpectedRevision {
		return ProjectAccessRequest{}, StaleProjectAccessRequest()
	}
	if status == "approved" && !applicantEligible {
		return ProjectAccessRequest{}, errs.Conflict("project_access_request_applicant_inactive", "申请人已停用或不再是该空间成员，无法授予项目权限")
	}
	existing.Status, existing.GrantedRole, existing.DecidedByMemberID = status, role, reviewerID
	existing.Revision++
	return existing, nil
}

func (input WithdrawProjectAccessRequestInput) Withdraw(existing ProjectAccessRequest, memberID string) (ProjectAccessRequest, error) {
	if memberID != existing.ApplicantMemberID {
		return ProjectAccessRequest{}, ProjectAccessHidden()
	}
	if input.ExpectedRevision < 1 {
		return ProjectAccessRequest{}, errs.Invalid("invalid_revision", "请提供当前项目访问申请的修订号")
	}
	if existing.Status == "withdrawn" && input.ExpectedRevision == existing.Revision-1 {
		return existing, nil
	}
	if existing.Status != "pending" || existing.Revision != input.ExpectedRevision {
		return ProjectAccessRequest{}, StaleProjectAccessRequest()
	}
	existing.Status = "withdrawn"
	existing.Revision++
	return existing, nil
}
