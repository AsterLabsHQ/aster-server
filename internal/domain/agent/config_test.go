package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/platform/errs"
)

func testSkill(id, version, text string) Skill {
	sum := sha256.Sum256([]byte(text))
	return Skill{ID: id, Version: version, SHA256: hex.EncodeToString(sum[:]), Markdown: text}
}

func testConfig() ConfigInput {
	return ConfigInput{
		Enabled: true, RuntimeID: "019415a9-9af7-7ba0-b203-1247ee7f79b8",
		Profile: "codex-test", Model: "test-1.0",
		Instructions: "复核镜头\n- 对照参考资料\n- 信息不足时提问",
		Skills:       []Skill{testSkill("review", "v1.0", "# 复核\n\n**核对** 时间与数量。")},
		MCP:          MCPConfig{Tools: []string{"record_read", "ask_human"}},
	}
}

func TestConfigCanonicalDigest(t *testing.T) {
	input := testConfig()
	input.Skills = append(input.Skills, testSkill("audit", "1", "只读。"))
	content, digest, err := input.normalize()
	if err != nil || input.MaxParallel != 1 || input.MaxSeconds != 86400 {
		t.Fatalf("normalize: defaults %d and %d, error %v", input.MaxParallel, input.MaxSeconds, err)
	}
	if content.Skills[0].ID != "audit" || content.MCP.Tools[0] != "ask_human" ||
		input.Skills[0].ID != "review" || input.MCP.Tools[0] != "record_read" {
		t.Fatal("normalization must sort its own copies of skills and tools")
	}
	encoded, err := json.Marshal(content)
	if err != nil {
		t.Fatal(err)
	}
	expected := sha256.Sum256(encoded)
	if !bytes.Equal(digest, expected[:]) {
		t.Fatal("digest does not cover the immutable payload")
	}
	input.Enabled, input.ExpectedRevision, input.MaxParallel, input.MaxSeconds = false, 4, 2, 240
	slices.Reverse(input.Skills)
	slices.Reverse(input.MCP.Tools)
	_, again, err := input.normalize()
	if err != nil || !bytes.Equal(again, digest) {
		t.Fatalf("live limits or ordering changed the digest: %v", err)
	}
	for field, change := range map[string]func(*ConfigContent){
		"runtime":      func(c *ConfigContent) { c.RuntimeID = "019415a9-9af7-7ba0-b203-1247ee7f79b9" },
		"model":        func(c *ConfigContent) { c.Model += "b" },
		"profile":      func(c *ConfigContent) { c.Profile += "2" },
		"instructions": func(c *ConfigContent) { c.Instructions += "。" },
		"skills":       func(c *ConfigContent) { c.Skills = c.Skills[1:] },
		"tools":        func(c *ConfigContent) { c.MCP.Tools = c.MCP.Tools[:1] },
	} {
		changed := content
		change(&changed)
		if got, err := changed.digest(); err != nil || bytes.Equal(got, digest) {
			t.Errorf("expected changed digest for %s, got %v", field, err)
		}
	}
	input.Skills, input.MCP.Tools = nil, nil
	empty, _, err := input.normalize()
	if err != nil || empty.MCP.Tools == nil || empty.Skills == nil {
		t.Fatalf("empty arrays: %v", err)
	}
}

func TestConfigRejectsUnsafeText(t *testing.T) {
	for _, text := range []string{
		"", " \t\n", "\x00", "abc\x1b", "\xff", "https://example.invalid", "[link](file:///tmp/x)",
		"//example.invalid/", "data:text/html,secret", "javascript:alert(1)",
		"Bearer value", "OPENAI_API_KEY=value", "token: value", "Authorization: value",
		"ones_member_value", "ones_pat_value", "art1_value", "aru1_value", "sk-example123",
		"_art1_value_", "__aru1_value__", "_ones_secret_private_", "xart1_019415a9-9af7-7ba0-b203-1247ee7f79b8.value",
		"-----BEGIN PRIVATE KEY-----", "#!/bin/sh", "<Script>test</script>", "run --unsafe",
		"~~~bash\nexit\n~~~", "powershell -Command exit", "$(echo test)",
	} {
		if safeConfigText(text) {
			t.Errorf("unsafe text accepted: %q", text)
		}
	}
	for _, text := range []string{
		"请核对正文。", "# 标题\r\n\n- **组长**\t待审", "SHOT-1 (v1.2) & SHOT-2", "A --> B\n---\nC", "part1_intro", "task-description",
	} {
		if !safeConfigText(text) {
			t.Errorf("ordinary text rejected: %q", text)
		}
	}
}

func TestConfigRejectsInvalidInputBeforeWrite(t *testing.T) {
	cases := map[string]func(*ConfigInput){
		"negative revision":   func(c *ConfigInput) { c.ExpectedRevision = -1 },
		"negative parallel":   func(c *ConfigInput) { c.MaxParallel = -1 },
		"negative seconds":    func(c *ConfigInput) { c.MaxSeconds = -1 },
		"UUID":                func(c *ConfigInput) { c.RuntimeID = strings.ToUpper(c.RuntimeID) },
		"path":                func(c *ConfigInput) { c.Profile = "../evil" },
		"command":             func(c *ConfigInput) { c.Profile = "codex --unsafe" },
		"argument":            func(c *ConfigInput) { c.Model = "--unsafe" },
		"credential":          func(c *ConfigInput) { c.Model = "ones_pat_value" },
		"id length":           func(c *ConfigInput) { c.Skills[0].ID = strings.Repeat("a", 65) },
		"no version":          func(c *ConfigInput) { c.Skills[0].Version = "" },
		"bad skill id":        func(c *ConfigInput) { c.Skills[0].ID = "/tool" },
		"skill digest":        func(c *ConfigInput) { c.Skills[0].Markdown += "\n" },
		"noncanonical digest": func(c *ConfigInput) { c.Skills[0].SHA256 = strings.ToUpper(c.Skills[0].SHA256) },
		"empty skills text":   func(c *ConfigInput) { c.Skills[0] = testSkill("review", "1", " ") },
		"duplicate skill":     func(c *ConfigInput) { c.Skills = append(c.Skills, testSkill("review", "v2", "text")) },
		"unsafe skill":        func(c *ConfigInput) { c.Skills[0] = testSkill("review", "1", "art1_value") },
		"unsafe instructions": func(c *ConfigInput) { c.Instructions = "https://example.invalid" },
		"duplicate tool":      func(c *ConfigInput) { c.MCP.Tools = []string{"record_read", "record_read"} },
		"unknown tool":        func(c *ConfigInput) { c.MCP.Tools = []string{"file_upload"} },
		"oversize skill":      func(c *ConfigInput) { c.Skills[0] = testSkill("review", "1", strings.Repeat("镜", maxSkillBytes/3)) },
		"oversize config":     func(c *ConfigInput) { c.Instructions = strings.Repeat("a", maxConfigBytes-1) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			input := testConfig()
			change(&input)
			_, err := NewService(nil).Publish(t.Context(), Command{}, "agent", input)
			if !errs.HasCode(err, "invalid_agent_config") {
				t.Fatalf("got error %v", err)
			}
		})
	}
}

func TestConfigJSONBStrictRoundTrip(t *testing.T) {
	var skills []Skill
	if !decodeStoredJSON([]byte(`[ { "sha256":"test", "markdown":"&", "id":"review", "version":"1" } ]`), &skills) {
		t.Fatal("object key order, escaping and whitespace should not change content")
	}
	for _, value := range []string{`{"tools":[],"extra":true}`, `{"Tools":[]}`, `{}`, `null`} {
		if decodeStoredJSON([]byte(value), &MCPConfig{}) {
			t.Errorf("accepted %s", value)
		}
	}
}
