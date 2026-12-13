package contractpack

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Object describes a properties declaration at its resolved JSON pointer.
// A single open request path violates the contract. A single closed response
// path makes adding a field breaking, even if another response is open.
type Object struct {
	Request        bool
	OpenRequest    bool
	ClosedResponse bool
	Properties     map[string]bool
}

var escapeToken = strings.NewReplacer("~", "~0", "/", "~1")
var unescapeToken = strings.NewReplacer("~1", "/", "~0", "~")

func fields(v any) map[string]any {
	// yaml.v3 uses interface keys for unquoted status codes.
	if m, ok := v.(map[any]any); ok {
		out := make(map[string]any, len(m))
		for k, value := range m {
			out[fmt.Sprint(k)] = value
		}
		return out
	}
	m, _ := v.(map[string]any)
	return m
}

func resolveRef(root map[string]any, ref string) (string, any, error) {
	path, err := url.PathUnescape(strings.TrimPrefix(ref, "#"))
	if err != nil || !strings.HasPrefix(ref, "#/") {
		return "", nil, fmt.Errorf("invalid local reference %q", ref)
	}
	var value any = root
	for _, token := range strings.Split(path[1:], "/") {
		if items, ok := value.([]any); ok {
			i, err := strconv.Atoi(token)
			if err != nil || i < 0 || i >= len(items) {
				return "", nil, fmt.Errorf("invalid array reference %q", ref)
			}
			value = items[i]
		} else {
			value = fields(value)[unescapeToken.Replace(token)]
		}
		if value == nil {
			return "", nil, fmt.Errorf("unresolved reference %q", ref)
		}
	}
	return path, value, nil
}

// AnalyzeObjects follows request and response payloads only. References and
// composition apply to the same instance. Descending into a field, map value
// or array element always starts a new instance with its own closure rules.
func AnalyzeObjects(data []byte) (map[string]Object, error) {
	var root map[string]any
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	type branchMode uint8
	const (
		normal branchMode = iota
		branchRoot
		branchChild
		branchRef
	)
	type visit struct {
		path                   string
		request, body, covered bool
		branch                 branchMode
	}
	objects := make(map[string]Object)
	seen := make(map[visit]bool)
	type entry struct {
		visit
		node map[string]any
	}
	var pending []entry
	add := func(v visit, value any) {
		if node := fields(value); node != nil && !seen[v] {
			seen[v] = true
			pending = append(pending, entry{v, node})
		}
	}
	for route, item := range fields(root["paths"]) {
		for _, method := range []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"} {
			op := fields(fields(item)[method])
			if op == nil {
				continue
			}
			path := "/paths/" + escapeToken.Replace(route) + "/" + method
			add(visit{path: path + "/requestBody", request: true, body: true}, op["requestBody"])
			for status, resp := range fields(op["responses"]) {
				if !strings.HasPrefix(status, "x-") {
					add(visit{path: path + "/responses/" + escapeToken.Replace(status), body: true}, resp)
				}
			}
		}
	}
	for len(pending) > 0 {
		last := len(pending) - 1
		v := pending[last]
		pending = pending[:last]
		node := v.node
		covered := v.covered || node["unevaluatedProperties"] == false
		childMode, refMode := normal, normal
		if v.branch != normal {
			childMode, refMode = branchChild, branchRef
		}
		if ref, ok := node["$ref"].(string); ok {
			ptr, target, err := resolveRef(root, ref)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", v.path, err)
			}
			add(visit{path: ptr, request: v.request, body: v.body, covered: covered, branch: refMode}, target)
		}
		child := func(suffix string, value any, covered bool) {
			add(visit{path: v.path + suffix, request: v.request, covered: covered, branch: childMode}, value)
		}
		if v.body {
			for media, content := range fields(node["content"]) {
				child("/content/"+escapeToken.Replace(media)+"/schema", fields(content)["schema"], false)
			}
			continue
		}
		// Branches refine the current instance without inheriting its closure.
		// A $ref qualifies its target, but descendants can still be partial.
		for _, name := range []string{"then", "else"} {
			add(visit{path: v.path + "/" + name, request: v.request, branch: branchRoot}, node[name])
		}
		for name, value := range fields(node["dependentSchemas"]) {
			add(visit{path: v.path + "/dependentSchemas/" + escapeToken.Replace(name), request: v.request, branch: branchRoot}, value)
		}
		props := fields(node["properties"])
		for name, value := range props {
			child("/properties/"+escapeToken.Replace(name), value, false)
		}
		qualifies := v.branch == normal || v.branch == branchRef || (v.branch == branchChild && node["type"] == "object")
		if props != nil && qualifies {
			obj := objects[v.path]
			closed := covered || node["additionalProperties"] == false
			obj.Request = obj.Request || v.request
			obj.OpenRequest = obj.OpenRequest || (v.request && !closed)
			obj.ClosedResponse = obj.ClosedResponse || (!v.request && closed)
			obj.Properties = make(map[string]bool, len(props))
			for name := range props {
				obj.Properties[name] = true
			}
			objects[v.path] = obj
		}
		child("/items", node["items"], false)
		if v.branch != normal {
			continue
		}
		child("/additionalProperties", node["additionalProperties"], false)
		for _, name := range []string{"prefixItems", "allOf", "oneOf", "anyOf"} {
			items, _ := node[name].([]any)
			for i, value := range items {
				child("/"+name+"/"+strconv.Itoa(i), value, name != "prefixItems" && covered)
			}
		}
	}
	return objects, nil
}
