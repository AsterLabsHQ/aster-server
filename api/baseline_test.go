package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Preserve the original canonical JSON fingerprints, including path-level
// parameters, errors, security, headers, examples and non-schema components.
func TestOpenAPIBaseline(t *testing.T) {
	sum := func(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
	digest := func(v any) string {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			t.Fatal(err)
		}
		return sum(bytes.TrimSuffix(b.Bytes(), []byte("\n")))
	}
	read := func(name string) string {
		b, err := os.ReadFile("../tools/protogen/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	if sum(OpenAPI()) != read("openapi.sha256") {
		t.Error("published OpenAPI bytes changed")
	}
	var doc map[string]any
	if err := yaml.Unmarshal(OpenAPI(), &doc); err != nil {
		t.Fatal(err)
	}
	actual := map[string]string{}
	for path, raw := range doc["paths"].(map[string]any) {
		item := raw.(map[string]any)
		for method, operation := range item {
			if method != "parameters" {
				id := operation.(map[string]any)["operationId"].(string)
				actual[strings.ToUpper(method)+" "+path] = id + " " + digest([]any{item["parameters"], operation})
			}
		}
	}
	for category, raw := range doc["components"].(map[string]any) {
		for key, value := range raw.(map[string]any) {
			actual[category+"/"+key] = digest(value)
		}
	}
	delete(doc, "paths")
	delete(doc, "components")
	actual["document"] = digest(doc)
	check := func(key, want string) {
		if actual[key] != want {
			t.Errorf("OpenAPI baseline mismatch: %s", key)
		}
		delete(actual, key)
	}
	for line := range strings.SplitSeq(read("baseline.tsv"), "\n") {
		if !strings.HasPrefix(line, "#") {
			c := strings.Split(line, "\t")
			check(c[0]+" "+c[1], c[2]+" "+c[8])
		}
	}
	for line := range strings.SplitSeq(read("components.sha256"), "\n") {
		c := strings.Fields(line)
		check(c[1], c[0])
	}
	for name := range actual {
		t.Errorf("unexpected OpenAPI entry: %s", name)
	}
}
