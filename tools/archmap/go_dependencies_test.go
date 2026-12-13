package archmap

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoDependencyMapFollowsTypedCallsAndContextCycles(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.org/frozen/aster-server\n\ngo 1.25.0\n",
		"internal/store/records.go": `package store
type Header struct{}
type Store struct{}
func (Store) ReadTitle(h Header) { queueNotification(h) }
func reopen(h Header) { Store{}.ReadTitle(h) }
`,
		"internal/store/member_notification_merge.go": `package store
func queueNotification(h Header) { reopen(h) }
`,
		"internal/api/records.go": `package api
import "example.org/frozen/aster-server/internal/store"
type Store interface { ReadTitle(store.Header) }
func handler(storage Store) { storage.ReadTitle(store.Header{}) }
`,
	}
	for name, source := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	var report bytes.Buffer
	if err := WriteGoDependencyMap(t.Context(), root, "fixture", &report); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"| workitem | notification | 1 | 0 | 0 |",
		"| notification | workitem | 1 | 0 | 1 |",
		"- notification、workitem",
		"[`store.queueNotification`](../../internal/store/member_notification_merge.go#L2)",
		"[`api.handler`](../../internal/api/records.go#L4) · workitem",
		"Store 接口 → workitem · [`store.(Store).ReadTitle`]",
		"类型 → workitem · [`store.Header`]",
	} {
		if !strings.Contains(report.String(), expected) {
			t.Errorf("dependency report omitted %q", expected)
		}
	}
	if strings.Contains(report.String(), root) {
		t.Error("dependency report contains the local worktree path")
	}
}
