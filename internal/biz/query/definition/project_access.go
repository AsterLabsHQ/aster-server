// Package definition scopes project access queries to an applicant or reviewer.
package definition

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

type ProjectAccessReader interface {
	ProjectAccessAvailability(ctx context.Context, actor configmodel.Actor, projectID string) (definitionmodel.ProjectAccessAvailability, error)
	ProjectAccessRequestDetail(ctx context.Context, actor configmodel.Actor, projectID, requestID string) (definitionmodel.ProjectAccessRequest, error)
	ProjectAccessRequests(ctx context.Context, actor configmodel.Actor, projectID string, query ProjectAccessRequestQuery) (ProjectAccessRequestPage, error)
}

type ProjectAccessRequestQuery struct {
	View   string
	Status string
	Limit  int
	Cursor string
}

type ProjectAccessRequestPage struct {
	Items      []definitionmodel.ProjectAccessRequest `json:"items"`
	NextCursor string                                 `json:"nextCursor,omitempty"`
}

type ProjectAccessPosition struct {
	Scope string     `json:"scope"`
	At    *time.Time `json:"at"`
	ID    string     `json:"id"`
}

func (q *ProjectAccessRequestQuery) Position(actor configmodel.Actor, projectID string) (ProjectAccessPosition, error) {
	if q.Limit == 0 {
		q.Limit = 50
	}
	if q.Limit < 1 || q.Limit > 100 {
		return ProjectAccessPosition{}, errs.Invalid("invalid_limit", "每页申请数量须为 1 至 100")
	}
	if q.View == "" {
		q.View = "mine"
	}
	if q.View != "mine" && q.View != "review" {
		return ProjectAccessPosition{}, errs.Invalid("invalid_project_access_request_filter", "请选择我的申请或审批视图")
	}
	switch q.Status {
	case "":
		if q.View == "review" {
			q.Status = "pending"
		}
	case "pending", "approved", "rejected", "withdrawn", "closed":
	default:
		return ProjectAccessPosition{}, errs.Invalid("invalid_project_access_request_filter", "请选择有效的项目访问申请状态")
	}
	parts := []string{"project_access_requests", actor.TenantID(), projectID, actor.MemberID(), q.View, q.Status}
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	scope := base64.RawURLEncoding.EncodeToString(digest[:])
	if q.Cursor == "" {
		return ProjectAccessPosition{Scope: scope}, nil
	}
	invalid := errs.Invalid("invalid_cursor", "项目访问申请的分页标识无效")
	if len(q.Cursor) > 512 {
		return ProjectAccessPosition{}, invalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
	var position ProjectAccessPosition
	if err != nil || json.Unmarshal(raw, &position) != nil || position.Scope != scope ||
		position.At == nil || position.At.IsZero() || !validate.ConfigIdentifierPattern.MatchString(position.ID) {
		return ProjectAccessPosition{}, invalid
	}
	return position, nil
}

func (p ProjectAccessPosition) Next(last definitionmodel.ProjectAccessRequest) (string, error) {
	p.At, p.ID = &last.CreatedAt, last.ID
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
