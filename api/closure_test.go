package api

import (
	"fmt"
	"slices"
	"testing"
)

func testClosureFixtures(t *testing.T) {
	const spec = `paths:
  /a~b:
    post:
      parameters: [{in: query, name: ignored, schema: {properties: {x: {}}}}]
      requestBody: {$ref: '#/components/requestBodies/Input'}
      responses:
        200: {$ref: '#/components/responses/Output'}
components:
  requestBodies:
    Input:
      content:
        application/json:
          schema: %s
  responses:
    Output:
      content:
        application/json:
          schema: %s
  schemas:
    Node:
      properties:
        next: {$ref: '#/components/schemas/Node'}
      additionalProperties: false
    Part: {properties: {id: {}}}
    Trigger:
      additionalProperties: false
      properties:
        deadline:
          properties:
            source: {type: object, properties: {id: {}}}
    Unused: {properties: {ignored: {}}}
`
	const (
		req    = "/components/requestBodies/Input/content/application~1json/schema"
		res    = "/components/responses/Output/content/application~1json/schema"
		node   = "{$ref: '#/components/schemas/Node'}"
		part   = "{$ref: '#/components/schemas/Part'}"
		open   = "{properties: {id: {}}}"
		closed = "{properties: {id: {}}, additionalProperties: false}"
	)
	check := func(name, input, output string, want ...string) {
		t.Run(name, func(t *testing.T) {
			got := closureIssues([]byte(fmt.Sprintf(spec, input, output)))
			if !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
	check("self", closed, open)
	check("unevaluated", "{properties: {}, unevaluatedProperties: false}", "{}")
	check("free and map", "{additionalProperties: {type: object}}", "{type: object}")
	check("shared recursive", node, node)
	check("response recursive", "{}", node, "/components/schemas/Node: closed response-only object")
	check("both directions", open, closed, req+": open request object", res+": closed response-only object")
	check("nested items", "{items: "+closed+"}", "{items: "+open+"}")
	check("map values", "{additionalProperties: "+open+"}", "{}", req+"/additionalProperties: open request object")
	check("ref sibling", "{$ref: '#/components/schemas/Part', unevaluatedProperties: false}", part)
	check("direct and composed", "{allOf: [{unevaluatedProperties: false, allOf: ["+part+"]}, "+part+"]}", "{}",
		"/components/schemas/Part: open request object")
	check("unresolved ref", "{$ref: '#/components/schemas/Missing'}", "{}",
		req+`: unresolved reference "#/components/schemas/Missing"`)
	check("outer does not close nested objects",
		"{unevaluatedProperties: false, allOf: [{properties: {'a/b~': {items: "+open+"}}}], prefixItems: ["+open+"]}", "{}",
		req+"/allOf/0/properties/a~1b~0/items: open request object", req+"/prefixItems/0: open request object")
	check("then response ref", "{}", "{if: {}, then: {properties: {data: "+node+"}}}",
		"/components/schemas/Node: closed response-only object")
	check("then response inline", "{}",
		"{if: {}, then: {properties: {data: {type: object, properties: {id: {}}, additionalProperties: false}}}}",
		res+"/then/properties/data: closed response-only object")
	check("then request ref", "{if: {}, then: "+part+", unevaluatedProperties: false}", "{}",
		"/components/schemas/Part: open request object")
	check("then partial constraints", "{if: {}, then: {type: object, properties: {resource: "+open+"}}}", "{}")
	check("partial constraints below then ref", "{if: {}, then: {$ref: '#/components/schemas/Trigger'}}", "{}",
		"/components/schemas/Trigger/properties/deadline/properties/source: open request object")
	check("else descends through partial constraints",
		"{if: false, else: {properties: {resource: {properties: {roles: {items: "+part+"}}}}}}", "{}",
		"/components/schemas/Part: open request object")
	check("dependent schema", "{dependentSchemas: {'a/b~': {properties: {data: {type: object, properties: {id: {}}}}}}}", "{}",
		req+"/dependentSchemas/a~1b~0/properties/data: open request object")
	check("ignore if and not", "{if: "+part+", not: "+part+"}", "{}")
	for _, key := range []string{"allOf", "oneOf", "anyOf"} {
		composed := "{unevaluatedProperties: false, " + key + ": [" + part + "]}"
		check(key, composed, open)
		check(key+" response", "{}", composed, "/components/schemas/Part: closed response-only object")
		check(key+" request", "{additionalProperties: false, "+key+": ["+open+"]}", "{}", req+"/"+key+"/0: open request object")
	}
}
