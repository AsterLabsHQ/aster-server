package agent

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

// RunEnded identifies the terminal states that receive an end timestamp.
func RunEnded(status string) bool {
	return status == "completed" || status == "failed" || status == "cancelled"
}

func RunActive(status string) bool {
	switch status {
	case "queued", "claimed", "running", "waiting_input", "suspended":
		return true
	}
	return false
}

// CanTransition checks a proposed change to an existing run. A denied trigger
// is recorded on creation and can never be the result of a later transition.
func (r Run) CanTransition(to, reason string) bool {
	from := r.Status
	if reason == "trigger_denied" || !RunActive(from) {
		return false
	}
	switch to {
	case "failed", "cancelled":
		return true
	case "queued":
		return from == "claimed" || from == "waiting_input" || from == "suspended"
	case "claimed":
		return from == "queued"
	case "running":
		return from == "claimed"
	case "waiting_input":
		return from == "running" || from == "suspended"
	case "suspended":
		return from != "suspended"
	case "completed":
		return from == "running"
	}
	return false
}

// ValidRunStatus accepts both active and terminal states.
func ValidRunStatus(status string) bool { return RunActive(status) || RunEnded(status) }

// Normalize applies the default mode before hashing the idempotent request.
func (in *StartRunInput) Normalize() error {
	if in.Mode == "" {
		in.Mode = "consult"
	}
	if !validate.ConfigIdentifier(in.AgentID) || (in.Mode != "consult" && in.Mode != "execute") ||
		!ValidInstruction(in.Instruction) {
		return errs.Invalid("invalid_run_input", "请提供有效的智能体、模式和本次指令")
	}
	return nil
}

func ValidInstruction(text string) bool {
	return len(text) <= 8192 && utf8.ValidString(text) && strings.TrimSpace(text) != "" &&
		!configCredential.MatchString(text) && !strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r'
	})
}
