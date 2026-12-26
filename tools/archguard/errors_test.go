package archguard

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestErrorCatalog(t *testing.T) {
	root := filepath.Join("..", "..")
	want, err := ErrorCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(ErrorCatalogFile)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), want) {
		t.Errorf("%s is out of date, run: go run -mod=readonly ./cmd/archmap -errors", ErrorCatalogFile)
	}
}

func TestErrorCatalogReadsSource(t *testing.T) {
	const imports = "import \"github.com/AsterLabsHQ/aster-server/internal/biz/errs\"\n"
	for name, test := range map[string]struct{ body, want string }{
		"wrapper": {
			body: imports + `const missing = "item_" + "missing"
func gone(code, text string) error { return errs.New(410, code, text) }
func one() error { return gone(missing, "已删除") }
func two() error { return gone("item_expired", describe()) }
func describe() string { return "x" }`,
			want: `{"code":"item_expired","status":[410],"messages":["x"]},{"code":"item_missing","status":[410],"messages":["已删除"]}`,
		},
		"variable and closure": {
			body: imports + `func check(open bool) error {
	code := "item_closed"
	if open {
		code = "item_open"
	}
	fail := func(code string) error { return errs.New(409, code, "冲突") }
	if open {
		return fail(code)
	}
	return fail(reason())
}
func reason() string { return "item_locked" }`,
			want: `{"code":"item_closed","status":[409],"messages":["冲突"]},{"code":"item_locked","status":[409],"messages":["冲突"]},{"code":"item_open","status":[409],"messages":["冲突"]}`,
		},
		"two codes": {
			body: imports + `func check(kind, missing, closed string) error {
	if kind == "" {
		return errs.New(404, missing, "不存在")
	}
	return errs.New(409, closed, "已关闭")
}
func item() error { return check("", "item_missing", "item_closed") }
func plan() error { return check("", "plan_missing", "plan_closed") }`,
			want: `{"code":"item_closed","status":[409],"messages":["已关闭"]},{"code":"item_missing","status":[404],"messages":["不存在"]},{"code":"plan_closed","status":[409],"messages":["已关闭"]},{"code":"plan_missing","status":[404],"messages":["不存在"]}`,
		},
		"issue and hook": {
			body: `type issue struct{ Code, Message string }
type handler struct{ hooks struct{ WriteError func(any, int, string, string) error } }
func preview() []issue { return []issue{{}, issue{Code: "item_skipped", Message: "已跳过"}} }
func relay(from issue) issue { return issue{Code: from.Code, Message: from.Message} }
func (h handler) serve() error { return h.hooks.WriteError(nil, 400, "invalid_item", "bad item") }`,
			want: `{"code":"invalid_item","status":[400],"messages":["bad item"]},{"code":"item_skipped","status":[],"messages":["已跳过"]}`,
		},
		"result fields": {
			body: `type row struct{ ErrorCode, ErrorMessage, WarningCode, WarningMessage string }
type state struct{ ErrorCode string }
func skip() row { return row{ErrorCode: "parent_failed", ErrorMessage: "父项失败"} }
func check(rows []row, log *state, known, renamed bool) {
	log.ErrorCode = "request_aborted"
	rows[0].ErrorCode = ""
	rows[0].ErrorMessage = ""
	if !known {
		rows[0].ErrorCode = "unknown_column"
		if renamed {
			rows[0].ErrorMessage = "找不到名称"
		} else {
			rows[0].ErrorMessage = "找不到标识"
		}
		return
	}
	if renamed {
		rows[0].WarningCode = "label_mismatch"
		rows[0].WarningMessage = "名称不一致"
	}
	rows[1].ErrorCode = "read_only"
	rows[1].ErrorMessage = "只读"
}`,
			want: `{"code":"label_mismatch","status":[],"messages":["名称不一致"]},{"code":"parent_failed","status":[],"messages":["父项失败"]},{"code":"read_only","status":[],"messages":["只读"]},{"code":"unknown_column","status":[],"messages":["找不到名称","找不到标识"]}`,
		},
		"dynamic result": {
			body: `type row struct{ ErrorCode, ErrorMessage string }
func set(rows []row, kind string) {
	rows[0].ErrorCode = "bad_" + kind
	rows[0].ErrorMessage = "无效"
}`,
		},
		"dynamic": {
			body: imports + `func fail(scope string) error { return errs.New(400, "invalid_"+scope, "无效") }`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for path, content := range map[string]string{
				"internal/biz/errs/errs.go": "package errs\ntype Error struct {\n\tCode string\n\tMessage string\n\tStatus int\n}\n" +
					"func New(status int, code, message string) *Error { return &Error{Status: status, Code: code, Message: message} }\n",
				"internal/item/item.go": "package item\n" + test.body + "\n",
			} {
				path = filepath.Join(root, filepath.FromSlash(path))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			document, err := ErrorCatalog(root)
			if test.want == "" {
				if err == nil {
					t.Fatalf("a code that is not constant was accepted: %s", document)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got bytes.Buffer
			if err := json.Compact(&got, document); err != nil {
				t.Fatal(err)
			}
			if got.String() != `{"errors":[`+test.want+`]}` {
				t.Errorf("got %s", got.String())
			}
		})
	}
}
