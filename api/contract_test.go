package api

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/AsterLabsHQ/aster-server/tools/contractpack"
)

func TestOpenAPIContract(t *testing.T) {
	t.Run("fixtures", testContractFixtures)
	root := mustParseYAML(t, OpenAPI())
	issues, budget := yamlIssues(root)
	t.Run("YAML", reportIssues(issues))
	if len(issues) == 0 {
		t.Run("semantics", reportIssues(semanticIssues(root, descriptionTargets, budget)))
		t.Run("closure", reportIssues(closureIssues(OpenAPI())))
	}
}

func closureIssues(data []byte) []string {
	objects, err := contractpack.AnalyzeObjects(data)
	if err != nil {
		return []string{err.Error()}
	}
	var issues []string
	for path, obj := range objects {
		switch {
		case obj.OpenRequest:
			issues = append(issues, path+": open request object")
		case !obj.Request && obj.ClosedResponse:
			issues = append(issues, path+": closed response-only object")
		}
	}
	slices.Sort(issues)
	return issues
}

func reportIssues(issues []string) func(*testing.T) {
	return func(t *testing.T) {
		for _, issue := range issues {
			t.Error(issue)
		}
	}
}

func mustParseYAML(t *testing.T, data []byte) *yaml.Node {
	t.Helper()
	root, err := parseYAML(data)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func parseYAML(data []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("reading YAML document: %w", err)
	}
	if len(doc.Content) != 1 || doc.Content[0].Tag == "!!null" {
		return nil, fmt.Errorf("empty YAML document")
	}
	if err := dec.Decode(new(yaml.Node)); err != io.EOF {
		if err != nil {
			return nil, fmt.Errorf("trailing YAML: %w", err)
		}
		return nil, fmt.Errorf("unexpected second YAML document")
	}
	return doc.Content[0], nil
}

func yamlIssues(root *yaml.Node) (issues []string, budget int) {
	ancestors := make(map[*yaml.Node]bool)
	var visit func(*yaml.Node)
	visit = func(node *yaml.Node) {
		// Eight visits per source node allow ordinary reuse but bound alias expansion.
		budget += 8
		if node.Kind == yaml.AliasNode && ancestors[node.Alias] {
			issues = append(issues, fmt.Sprintf("line %d: cyclic alias *%s", node.Line, node.Value))
		}
		if node.Anchor != "" {
			ancestors[node] = true
			defer delete(ancestors, node)
		}
		for _, child := range node.Content {
			visit(child)
		}
		if node.Kind != yaml.MappingNode {
			return
		}
		style := "block"
		if node.Style&yaml.FlowStyle != 0 {
			style = "flow"
		}
		seen := make(map[string]int)
		for i := 0; i < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			switch {
			case key.Kind == yaml.AliasNode:
				issues = append(issues, fmt.Sprintf("line %d: alias key *%s", key.Line, key.Value))
			case key.Kind != yaml.ScalarNode:
				issues = append(issues, fmt.Sprintf("line %d: complex mapping key", key.Line))
			case key.Tag == "!!merge":
				issues = append(issues, fmt.Sprintf("line %d: merge key %q", key.Line, key.Value))
			default:
				if first, ok := seen[key.Value]; ok {
					issues = append(issues, fmt.Sprintf("line %d: duplicate key %q (first on line %d)", key.Line, key.Value, first))
				} else {
					seen[key.Value] = key.Line
				}
			}
			// yaml.v3 preserves the text of explicit null and ~.
			if value.Tag == "!!null" && value.Value == "" {
				issues = append(issues, fmt.Sprintf("line %d: implicit null for %s mapping key %q", key.Line, style, key.Value))
			}
		}
	}
	visit(root)
	return issues, budget
}

type descriptionTarget struct{ keys, text string }

// These descriptions were truncated at commas. Update the assertions when
// intentionally changing the text or the direct keys of any of these objects.
var descriptionTargets = map[string]descriptionTarget{
	"/paths/~1open~1v1~1auth~1enter:complete/post/responses/303":                                    {"description", "Member session issued, continue to the organization"},
	"/components/schemas/CrossSpaceSyncDirection/properties/effective":                              {"type description", "The grant and enabled receiver configuration currently match. Each writeback also checks the actual edge, project definitions, records and field access."},
	"/components/schemas/TenantMember/properties/name":                                              {"type description", "Name shown in the tenant. For humans the tenant-specific name takes precedence over the account nickname and account name, in that order."},
	"/components/schemas/ProjectNodeConclusionOption/properties/outcome":                            {"type enum description", "Shown as passed, not passed or completed once the node completes."},
	"/components/schemas/ProjectTemplateImportReference/properties/id":                              {"$ref description", "For a reviewElement, use its library key."},
	"/components/schemas/ProjectTemplateImportRename/properties/targetKey":                          {"$ref description", "For a reviewElement, becomes the destination library key."},
	"/components/schemas/ProjectTreeViewSettings/properties/depth":                                  {"type minimum maximum description", "Displayed prefix depth, including the root."},
	"/components/schemas/RecordTreeQueryFields/properties/cursor":                                   {"type maxLength description", "Continuation bound to the caller, authorized view, search, and parent coordinate. Page size and expansion depth can change."},
	"/components/schemas/RecordScheduleBar/properties/scheduleRequired":                             {"type description", "For nodes, the pinned workflow's schedule display flag."},
	"/components/schemas/RecordTreeRow/properties/hasChildren":                                      {"type description", "True when this view can expand at least one child, including a context child."},
	"/components/schemas/RecordTreeRow/properties/childCursor":                                      {"type maxLength description", "Continuation when this expansion returned some but fewer than all of this parent’s visible children. When none fit, expand the parent without a cursor."},
	"/components/schemas/ProjectReviewElementGenerationSettings/properties/workflowId":              {"$ref description", "Optional target workflow. If absent, the target type's workflow selection rules apply."},
	"/components/schemas/RecordPlanScheduleItem/properties/plannedDurationChanged":                  {"type description", "The proposed result changes the saved planned duration. When true and plannedDurationWorkdays is absent, the override will be cleared."},
	"/components/schemas/ProjectNodeReviewIssues/properties/relationId":                             {"$ref description", "Published relation connecting the source type and review issue type in either direction. For a relation within one type, the review source is the outbound endpoint."},
	"/components/schemas/RecordNodeFlowSnapshot/properties/nodes/items/properties/canReadNodeTasks": {"type description", "Advisory task access for a milestone node, independent from personal planning."},
}

type nodeContext int

const (
	oasObject nodeContext = iota
	schemaObject
	linkObject
	linkMap
	objectMap
	extensibleMap // Paths and Responses also allow x-* extensions.
	schemaMap
	instanceData
)

// In a named map the key is a user-defined name, even if it spells a keyword.
func (ctx nodeContext) child(path, key string, value *yaml.Node) nodeContext {
	switch ctx {
	case schemaMap:
		return schemaObject
	case objectMap:
		return oasObject
	case linkMap:
		return linkObject
	}
	switch {
	case strings.HasPrefix(key, "x-"), ctx == linkObject && (key == "parameters" || key == "requestBody"):
		return instanceData
	case ctx == extensibleMap || ctx == linkObject:
		return oasObject
	case key == "links" && ctx == oasObject:
		return linkMap
	case path == "/components" && key == "schemas":
		return schemaMap
	case path == "/components":
		return objectMap
	}
	switch key {
	case "example", "default", "const", "enum", "dependentRequired", "scopes", "mapping", "security":
		return instanceData
	case "examples":
		if ctx == schemaObject && value.Kind == yaml.SequenceNode {
			return instanceData
		}
		return objectMap
	case "properties", "patternProperties", "$defs", "dependentSchemas":
		return schemaMap
	case "schema":
		return schemaObject
	case "paths", "responses":
		return extensibleMap
	case "webhooks", "content", "headers", "callbacks", "encoding", "variables":
		return objectMap
	case "value":
		if ctx == oasObject { // Example Object
			return instanceData
		}
	}
	// Nested schemas (including items and combinators) retain schema context.
	return ctx
}

func resolveValue(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

func isSchema(n *yaml.Node) bool {
	if n.Kind == yaml.MappingNode {
		return true
	}
	var b bool
	return n.Kind == yaml.ScalarNode && n.Tag == "!!bool" && n.Decode(&b) == nil
}

func semanticIssues(root *yaml.Node, targets map[string]descriptionTarget, budget int) []string {
	var issues []string
	missing := maps.Clone(targets)
	escape := strings.NewReplacer("~", "~0", "/", "~1")
	var walk func(*yaml.Node, string, nodeContext) bool
	walk = func(src *yaml.Node, path string, ctx nodeContext) bool {
		if ctx == instanceData {
			return true
		}
		node := resolveValue(src)
		// Charge all children up front, including keys and values checked inline.
		budget -= len(node.Content)
		if budget < 0 {
			issues = append(issues, fmt.Sprintf("line %d: visit budget exceeded at %s", src.Line, path))
			return false
		}
		if ctx == schemaMap && node.Kind != yaml.MappingNode {
			issues = append(issues, fmt.Sprintf("line %d: %s must be a mapping", node.Line, path))
			return true
		}
		switch node.Kind {
		case yaml.SequenceNode:
			for i, item := range node.Content {
				if !walk(item, fmt.Sprintf("%s/%d", path, i), ctx) {
					return false
				}
			}
		case yaml.MappingNode:
			if target, ok := missing[path]; ok {
				issues = append(issues, target.check(node, path)...)
				delete(missing, path)
			}
			for i := 0; i < len(node.Content); i += 2 {
				key, value := node.Content[i], resolveValue(node.Content[i+1])
				childPath := path + "/" + escape.Replace(key.Value)
				if ctx == schemaMap && !isSchema(value) {
					issues = append(issues, fmt.Sprintf("line %d: %s must be a mapping or boolean", key.Line, childPath))
					continue
				}
				if (ctx == oasObject || ctx == schemaObject || ctx == linkObject) && key.Value == "description" {
					if value.Kind != yaml.ScalarNode || value.Tag != "!!str" || strings.TrimSpace(value.Value) == "" {
						issues = append(issues, fmt.Sprintf("line %d: %s must be a non-empty string", key.Line, childPath))
					}
					continue
				}
				if !walk(node.Content[i+1], childPath, ctx.child(path, key.Value, value)) {
					return false
				}
			}
		}
		return true
	}
	if !walk(root, "", oasObject) {
		return issues
	}
	for _, path := range slices.Sorted(maps.Keys(missing)) {
		issues = append(issues, "missing object "+path)
	}
	return issues
}

func (target descriptionTarget) check(node *yaml.Node, path string) []string {
	var issues []string
	want := make(map[string]bool)
	for _, key := range strings.Fields(target.keys) {
		want[key] = true
	}
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i].Value
		if !want[key] {
			issues = append(issues, fmt.Sprintf("line %d: %s: extra key %q", node.Line, path, key))
		}
		delete(want, key)
		if key == "description" {
			if got := resolveValue(node.Content[i+1]).Value; got != target.text {
				issues = append(issues, fmt.Sprintf("line %d: %s/description = %q, want %q", node.Line, path, got, target.text))
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		issues = append(issues, fmt.Sprintf("line %d: %s: missing key %q", node.Line, path, key))
	}
	return issues
}

func testContractFixtures(t *testing.T) {
	t.Run("closure", testClosureFixtures)
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, tc := range []struct{ name, input, want string }{
		{"empty stream", "", "EOF"},
		{"empty document", "---\n", "empty YAML document"},
		{"second document", "{}\n---\n{}", "unexpected second YAML document"},
		{"empty second document", "{}\n---\n", "unexpected second YAML document"},
		{"invalid tail", "{}\n---\n[", "trailing YAML"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseYAML([]byte(tc.input)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want error containing %q", err, tc.want)
			}
		})
	}

	for _, tc := range []struct{ name, input, want string }{
		{"flow omission", read("implicit-null.yaml"), `line 2: implicit null for flow mapping key "continue to the organization"`},
		{"block omission in data", "example:\n  title:\n", `line 2: implicit null for block mapping key "title"`},
		{"omitted property", "schema: {properties: {foo: }}", `line 1: implicit null for flow mapping key "foo"`},
		{"duplicate keys", "tags:\n  - name: System\n    'name': Other\n", `line 3: duplicate key "name" (first on line 2)`},
		{"alias key", "base: &k name\nname: first\n*k : second\n", "line 3: alias key *k"},
		{"sequence key", "? [one, two]\n: first", "line 1: complex mapping key"},
		{"mapping key", "? {name: value}\n: first", "line 1: complex mapping key"},
		{"merge key", "base: &b {}\nobj: {<<: *b}", `line 2: merge key "<<"`},
		{"cyclic alias", "schema: &s\n  properties: {child: *s}", "line 2: cyclic alias *s"},
		{"cyclic sequence", "schema: {allOf: &seq [*seq]}", "line 1: cyclic alias *seq"},
		{"cyclic default", "schema: &s {default: *s}", "line 1: cyclic alias *s"},
		{"cyclic extension", "x-demo: &a [*a]", "line 1: cyclic alias *a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := yamlIssues(mustParseYAML(t, []byte(tc.input)))
			if !slices.Equal(got, []string{tc.want}) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}

	check := func(name, input string, targets map[string]descriptionTarget, limit int, want ...string) {
		t.Run(name, func(t *testing.T) {
			root := mustParseYAML(t, []byte(input))
			issues, budget := yamlIssues(root)
			if len(issues) != 0 {
				t.Fatal(issues)
			}
			if limit > 0 {
				budget = limit
			}
			if got := semanticIssues(root, targets, budget); !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
	semantic := func(name, input string, want ...string) { check(name, input, nil, 0, want...) }

	semantic("explicit nulls", read("explicit-null.yaml"))
	semantic("empty string in data", `example: ""`)
	semantic("schema members", "schema: {properties: {a: true, b: false, c: {}}}")
	for _, tc := range []struct{ name, value string }{
		{"quoted boolean", `"false"`}, {"invalid tagged boolean", "!!bool text"},
		{"text property", "text"}, {"null property", "null"}, {"number property", "1"}, {"array property", "[]"},
	} {
		semantic(tc.name, "schema: {properties: {foo: "+tc.value+"}}", "line 1: /schema/properties/foo must be a mapping or boolean")
	}
	semantic("invalid pattern", "schema: {patternProperties: {foo: []}}", "line 1: /schema/patternProperties/foo must be a mapping or boolean")
	semantic("invalid definition", "schema: {$defs: {foo: null}}", "line 1: /schema/$defs/foo must be a mapping or boolean")
	semantic("invalid dependency", "schema: {dependentSchemas: false}", "line 1: /schema/dependentSchemas must be a mapping")

	const payload = "{description: null, properties: []}"
	const data = "example: &data " + payload + "\n"
	semantic("example data", "example: "+payload)
	semantic("path extension", "paths: {x-demo: "+payload+"}")
	semantic("response extension", "responses: {x-demo: "+payload+"}")
	semantic("real schema", "schema: "+payload, "line 1: /schema/description must be a non-empty string", "line 1: /schema/properties must be a mapping")
	semantic("schema default", data+"schema: {default: *data}")
	semantic("schema const", data+"schema: {const: *data}")
	semantic("schema enum", data+"schema: {enum: [*data]}")
	semantic("schema examples", data+"schema: {examples: [{nested: *data}]}")
	semantic("schema extension", data+"schema: {x-sample: *data}")
	semantic("root extension", data+"x-aster: *data")

	semantic("link parameters", "responses: {default: {links: {next: {parameters: {description: 42}, requestBody: "+payload+"}}}}")
	semantic("link request body", "components: {links: {next: {operationId: submit, requestBody: {description: 42, properties: []}}}}")
	semantic("link description", "components: {links: {next: {description: null}}}", "line 1: /components/links/next/description must be a non-empty string")
	semantic("link server", "links: {next: {server: {description: null}}}", "line 1: /links/next/server/description must be a non-empty string")
	semantic("operation parameters", "parameters: [{description: null}]", "line 1: /parameters/0/description must be a non-empty string")
	semantic("operation request body", "post: {requestBody: {description: null}}", "line 1: /post/requestBody/description must be a non-empty string")

	semantic("names in schema maps", `components:
  schemas:
    description:
      properties: {description: {description: valid}, default: false, enum: true, value: {}}
      $defs: {description: {}, example: false}
      dependentSchemas: {description: true}
      dependentRequired: {description: [value]}
      patternProperties: {description: false}`)
	for _, key := range []string{"description", "example", "links", "dependentRequired", "scopes", "mapping", "security"} {
		semantic("property named "+key, "schema: {properties: {"+key+": {description: null}}}",
			"line 1: /schema/properties/"+key+"/description must be a non-empty string")
	}
	semantic("definition named enum", "schema: {$defs: {enum: {properties: []}}}", "line 1: /schema/$defs/enum/properties must be a mapping")
	semantic("component named default", "components: {parameters: {default: {description: ' '}}}", "line 1: /components/parameters/default/description must be a non-empty string")
	semantic("default response", "paths: {/test: {get: {responses: {default: {description: null}}}}}", "line 1: /paths/~1test/get/responses/default/description must be a non-empty string")
	semantic("named examples", "content: {application/json: {examples: {description: {description: valid, value: "+payload+"}}}}")
	semantic("example description", "content: {text/plain: {examples: {value: {description: null}}}}", "line 1: /content/text~1plain/examples/value/description must be a non-empty string")
	semantic("header named value", "headers: {value: {description: false}}", "line 1: /headers/value/description must be a non-empty string")
	semantic("header with x prefix", "headers: {x-demo: {description: null}}", "line 1: /headers/x-demo/description must be a non-empty string")
	semantic("value aliases", `x-text: &text valid
x-schema: &item {description: *text}
x-flag: &flag false
schema: {properties: {a: *item, b: *item, c: *flag}}`)
	semantic("alias in schema", "example: &data {properties: []}\nschema: {allOf: [*data, *data]}",
		"line 1: /schema/allOf/0/properties must be a mapping", "line 1: /schema/allOf/1/properties must be a mapping")
	check("alias budget", `x-a: &a {description: valid}
x-b: &b {allOf: [*a, *a]}
x-c: &c {allOf: [*b, *b]}
schema: *c
description: null`, descriptionTargets, 20, "line 2: visit budget exceeded at /schema/allOf/0/allOf/1")

	const path = "/components/schemas/ProjectTreeViewSettings/properties/depth"
	const prefix = `components:
  schemas:
    ProjectTreeViewSettings:
      properties:
        depth: {`
	const depth = `description: "Displayed prefix depth, including the root.", minimum: 1, type: integer`
	const complete = prefix + depth + ", maximum: 10}"
	targets := map[string]descriptionTarget{path: descriptionTargets[path]}
	check("reordered keys", complete, targets, 0)
	check("missing key", prefix+depth+"}", targets, 0, "line 5: "+path+`: missing key "maximum"`)
	check("extra key", prefix+depth+", maximum: 10, maximun: 10}", targets, 0, "line 5: "+path+`: extra key "maximun"`)
	check("changed description", strings.Replace(complete, "Displayed", "New", 1), targets, 0,
		"line 5: "+path+`/description = "New prefix depth, including the root.", want "Displayed prefix depth, including the root."`)
	check("missing object", "components: {schemas: {}}", targets, 0, "missing object "+path)
}
