package archguard

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestExternalWorkflowActionsArePinned(t *testing.T) {
	root := filepath.Join("..", "..", "..", ".github", "workflows")
	workflows, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	commitRef := regexp.MustCompile(`@[0-9a-fA-F]{40}$`)
	imageDigest := regexp.MustCompile(`@sha256:[0-9a-fA-F]{64}$`)
	for _, workflow := range workflows {
		ext := filepath.Ext(workflow.Name())
		if workflow.IsDir() || ext != ".yml" && ext != ".yaml" {
			continue
		}
		t.Run(workflow.Name(), func(t *testing.T) {
			source, err := os.ReadFile(filepath.Join(root, workflow.Name()))
			if err != nil {
				t.Fatal(err)
			}
			var doc yaml.Node
			if err := yaml.Unmarshal(source, &doc); err != nil {
				t.Fatal(err)
			}
			var check func(*yaml.Node)
			check = func(node *yaml.Node) {
				if node.Kind == yaml.MappingNode {
					for i := 0; i < len(node.Content); i += 2 {
						key, value := node.Content[i], node.Content[i+1]
						if key.Value != "uses" {
							continue
						}
						var ref string
						if err := value.Decode(&ref); err != nil {
							t.Errorf("line %d: invalid action reference: %v", value.Line, err)
							continue
						}
						switch {
						case strings.HasPrefix(ref, "./"):
						case strings.HasPrefix(ref, "docker://") && imageDigest.MatchString(ref):
						case !strings.HasPrefix(ref, "docker://") && commitRef.MatchString(ref):
						default:
							t.Errorf("line %d: external action reference must be immutable: %s", value.Line, ref)
						}
					}
				}
				for _, child := range node.Content {
					check(child)
				}
			}
			check(&doc)
		})
	}
}
