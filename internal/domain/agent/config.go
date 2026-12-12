package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"ones.local/backend/internal/platform/errs"
)

// ConfigInput replaces an agent's configuration. Revision zero registers an
// existing agent member for the first time.
type ConfigInput struct {
	ExpectedRevision int64     `json:"expectedRevision"`
	Enabled          bool      `json:"enabled"`
	MaxParallel      int       `json:"maxParallel"`
	MaxSeconds       int       `json:"maxSeconds"`
	RuntimeID        string    `json:"runtimeId"`
	Profile          string    `json:"profile"`
	Model            string    `json:"model"`
	Instructions     string    `json:"instructions"`
	Skills           []Skill   `json:"skills"`
	MCP              MCPConfig `json:"mcp"`
}

type Skill struct {
	ID       string `json:"id"`
	Version  string `json:"version"`
	SHA256   string `json:"sha256"`
	Markdown string `json:"markdown"`
}

type MCPConfig struct {
	Tools []string `json:"tools"`
}

// ConfigContent contains the complete immutable payload covered by Digest.
// Enabling the member or changing live limits never alters a pinned digest.
type ConfigContent struct {
	RuntimeID    string    `json:"runtimeId"`
	Profile      string    `json:"profile"`
	Model        string    `json:"model"`
	Instructions string    `json:"instructions"`
	Skills       []Skill   `json:"skills"`
	MCP          MCPConfig `json:"mcp"`
}

type AgentSummary struct {
	ID          string `json:"id"`
	Revision    int64  `json:"revision"`
	Version     int64  `json:"version"`
	Digest      string `json:"digest"`
	Enabled     bool   `json:"enabled"`
	MaxParallel int    `json:"maxParallel"`
	MaxSeconds  int    `json:"maxSeconds"`
	RuntimeID   string `json:"runtimeId"`
	Profile     string `json:"profile"`
	Model       string `json:"model"`
}

type Agent struct {
	AgentSummary
	Instructions string    `json:"instructions"`
	Skills       []Skill   `json:"skills"`
	MCP          MCPConfig `json:"mcp"`
}

const (
	maxSkillBytes  = 64 << 10
	maxConfigBytes = 256 << 10
)

var (
	configName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// Markdown emphasis may put an underscore immediately before a credential.
	// Match embedded credentials too, without treating e.g. "part1_intro" as D.
	configCredential = regexp.MustCompile(`(?i)(?:art1_|aru1_)[a-f0-9-]{36}\.|(?:^|[^a-z0-9])(?:art1_|aru1_)|` +
		`ones_(?:pat|app|secret|member|account|setup)_|(?:^|[^a-z0-9])sk-[a-z0-9_-]{8,}|gh[pousr]_|github_pat_|eyJ[\w-]+\.[\w-]+\.|-----BEGIN [A-Z ]*PRIVATE KEY|` +
		`\b(?:bearer\s+\S|(?:authorization|(?:[\w-]+[_-])?(?:api[_-]?key|token|secret|password))["']?\s*[:=])`)
	configCommand = regexp.MustCompile(`(?im)://|(?:^|[\s(<])//[a-z0-9]|\b(?:www\.|(?:file|https?|mailto|javascript|vbscript|data):\S)|` +
		`<\s*(?:script|iframe|object|embed)\b|<[^>]*\son[a-z]+\s*=|(?:^|\s)--[a-z]|\$\(|^\s*#!|` +
		"(?:`{3}|~{3})\\s*(?:bash|sh|zsh|shell|powershell|cmd|python|js|javascript)\\b|" +
		`^\s*(?:bash|sh|zsh|powershell|pwsh|cmd(?:\.exe)?|python[23]?|node|curl|wget)\s+[-/.\\]`)
)

// Only reviewed text is accepted. None of it is an executable, an argument
// vector, or a location from which the daemon should fetch content.
func safeConfigText(value string) bool {
	return utf8.ValidString(value) && strings.TrimSpace(value) != "" &&
		!strings.ContainsFunc(value, func(r rune) bool {
			return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
		}) && !configCredential.MatchString(value) && !configCommand.MatchString(value)
}

func validConfigName(s string) bool {
	return configName.MatchString(s) && !configCredential.MatchString(s)
}

func (in *ConfigInput) normalize() (ConfigContent, []byte, error) {
	if in.MaxParallel == 0 {
		in.MaxParallel = 1
	}
	if in.MaxSeconds == 0 {
		in.MaxSeconds = defaultMaxSeconds
	}
	if in.ExpectedRevision < 0 || in.MaxParallel < 1 || in.MaxSeconds < 1 || in.MaxParallel > math.MaxInt32 || in.MaxSeconds > math.MaxInt32 {
		return ConfigContent{}, nil, errs.Invalid("invalid_agent_config", "智能体版本号或运行限制无效")
	}
	content := ConfigContent{
		RuntimeID: in.RuntimeID, Profile: in.Profile, Model: in.Model, Instructions: in.Instructions,
		Skills: append([]Skill{}, in.Skills...), MCP: MCPConfig{Tools: append([]string{}, in.MCP.Tools...)},
	}
	slices.SortFunc(content.Skills, func(a, b Skill) int { return strings.Compare(a.ID, b.ID) })
	slices.Sort(content.MCP.Tools)
	digest, err := content.digest()
	return content, digest, err
}

// digest verifies the canonical order as well as every skill's raw UTF-8
// payload. The same checks run when a stored snapshot is read back from JSONB.
func (c ConfigContent) digest() ([]byte, error) {
	runtimeID, err := uuid.Parse(c.RuntimeID)
	if err != nil || runtimeID.String() != c.RuntimeID || runtimeID == uuid.Nil ||
		!validConfigName(c.Profile) || !validConfigName(c.Model) || !safeConfigText(c.Instructions) {
		return nil, errs.Invalid("invalid_agent_config", "运行时、适配器、模型或指令无效")
	}
	if c.Skills == nil || c.MCP.Tools == nil {
		return nil, errs.Invalid("invalid_agent_config", "技能和工具必须是数组")
	}
	for i, skill := range c.Skills {
		sum := sha256.Sum256([]byte(skill.Markdown))
		data, err := json.Marshal(skill)
		if err != nil || len(data) > maxSkillBytes || !validConfigName(skill.ID) || !validConfigName(skill.Version) ||
			i > 0 && c.Skills[i-1].ID >= skill.ID || !safeConfigText(skill.Markdown) || skill.SHA256 != hex.EncodeToString(sum[:]) {
			return nil, errs.Invalid("invalid_agent_config", "技能标识、版本、正文或摘要无效，技能不可重复或超过 64 KiB")
		}
	}
	for i, name := range c.MCP.Tools {
		if i > 0 && c.MCP.Tools[i-1] >= name {
			return nil, errs.Invalid("invalid_agent_config", "平台工具重复或顺序无效")
		}
		switch name {
		case "record_read", "record_search", "comment_read", "comment_add", "record_patch", "record_transition", "ask_human":
		default:
			return nil, errs.Invalid("invalid_agent_config", "不支持此平台工具")
		}
	}
	data, err := json.Marshal(c)
	if err != nil || len(data) > maxConfigBytes {
		return nil, errs.Invalid("invalid_agent_config", "智能体配置不能超过 256 KiB")
	}
	sum := sha256.Sum256(data)
	return sum[:], nil
}
