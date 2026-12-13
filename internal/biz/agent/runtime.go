package agent

import (
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

type IssueInput struct {
	Name string `json:"name"`
}

type Runtime struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Revision  int64      `json:"revision"`
	KeyEpoch  int64      `json:"keyEpoch"`
	ExpiresAt time.Time  `json:"expiresAt"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
}

// IssuedRuntime carries the one-time credential only after a successful commit.
type IssuedRuntime struct {
	Result
	Token string `json:"token"`
}

func (in IssueInput) Validate() error {
	if !validate.StrictConfigText(in.Name, 120) || in.Name != strings.TrimSpace(in.Name) || !SafeConfigText(in.Name) {
		return errs.Invalid("invalid_agent_runtime_name", "运行时名称须为 1 至 120 字且不得包含凭据")
	}
	return nil
}
