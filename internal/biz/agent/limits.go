package agent

import (
	"math"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

const DefaultMaxSeconds = 86400

type Limits struct {
	Revision    int64 `json:"revision"`
	MaxParallel int   `json:"maxParallel"`
	MaxSeconds  int   `json:"maxSeconds"`
}

type LimitsInput struct {
	ExpectedRevision int64 `json:"expectedRevision"`
	MaxParallel      int   `json:"maxParallel"`
	MaxSeconds       int   `json:"maxSeconds"`
}

func validLimits(revision int64, parallel, seconds int) bool {
	return revision >= 0 && parallel > 0 && parallel <= math.MaxInt32 && seconds > 0 && seconds <= math.MaxInt32
}

func (in LimitsInput) Validate() error {
	if !validLimits(in.ExpectedRevision, in.MaxParallel, in.MaxSeconds) {
		return errs.Invalid("invalid_agent_limits", "请提供有效版本和正整数并发数、执行时限")
	}
	return nil
}
