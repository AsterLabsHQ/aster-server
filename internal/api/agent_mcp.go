package api

import (
	"encoding/json"
	"io"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/agent"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/workitemkit"
)

const (
	agentMCPPath = "/mcp"
	mcpProtocol  = "2025-11-25"
)

// GET has no stream. The common credential guard still rejects an R here.
func rejectMCPStream(ctx kratoshttp.Context) error {
	ctx.Response().Header().Set("Allow", http.MethodPost)
	ctx.Response().Header().Set("Cache-Control", "no-store")
	ctx.Response().WriteHeader(http.StatusMethodNotAllowed)
	return nil
}

type mcpRequest struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (r mcpRequest) reply(ctx kratoshttp.Context, result any) error {
	return ctx.JSON(http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": r.ID, "result": result})
}

func (r mcpRequest) fail(ctx kratoshttp.Context, code int, message string) error {
	return ctx.JSON(http.StatusOK, map[string]any{
		"jsonrpc": "2.0", "id": r.ID, "error": map[string]any{"code": code, "message": message},
	})
}

func (r mcpRequest) invalidParams(ctx kratoshttp.Context) error {
	return r.fail(ctx, -32602, "Invalid params")
}

// Stateless Streamable HTTP. Tenant, project, participants and execution
// coordinates always come from the authenticated attempt, never RPC params.
func (s service) agentMCPRoute() authorizationHTTPBinding {
	entry := authz.HTTPEntry{Method: http.MethodPost, Path: agentMCPPath, Credentials: authz.CredentialAgentRun}
	return authorizationHTTPBinding{entry: entry, handler: s.authorizeAuthenticated(entry, s.handleMCP)}
}

func (s service) handleMCP(ctx kratoshttp.Context, req authenticatedHTTPRequest, subject authz.Subject) error {
	request := ctx.Request()
	if origins := request.Header.Values("Origin"); len(origins) != 0 && !slices.Equal(origins, []string{req.origin}) {
		return writeError(ctx, 403, "invalid_origin", "unexpected MCP origin")
	}
	if request.URL.RawQuery != "" {
		return writeError(ctx, 400, "invalid_query", "query parameters are not accepted")
	}
	if media, _, err := mime.ParseMediaType(request.Header.Get("Content-Type")); err != nil || media != "application/json" {
		return writeError(ctx, 415, "unsupported_media_type", "send an application/json body")
	}
	reader := limitRequestBody(ctx, maxJSONBody)
	defer reader.Close()
	raw, err := io.ReadAll(reader)
	if err != nil {
		writeJSONError(ctx, err)
		return nil
	}
	var r mcpRequest
	if !validate.ValidFieldJSON(raw) {
		return r.fail(ctx, -32700, "Parse error")
	}
	if !decodeMCPRequest(raw, &r) {
		return mcpRequest{}.fail(ctx, -32600, "Invalid Request")
	}
	versions := request.Header.Values("MCP-Protocol-Version")
	if (r.Method != "initialize" || len(versions) != 0) && !slices.Equal(versions, []string{mcpProtocol}) {
		return writeError(ctx, 400, "unsupported_protocol", "expected MCP-Protocol-Version "+mcpProtocol)
	}
	_, token, _ := strings.Cut(request.Header.Get("Authorization"), " ")
	switch r.Method {
	case "initialize":
		return r.initialize(ctx)
	case "notifications/initialized":
		if !r.validParams() {
			return writeError(ctx, 400, "invalid_notification", "unexpected notification parameters")
		}
		ctx.Response().WriteHeader(http.StatusAccepted)
		return nil
	case "ping":
		if !r.validParams() {
			return r.invalidParams(ctx)
		}
		return r.reply(ctx, struct{}{})
	case "tools/list":
		if !r.validParams() {
			return r.invalidParams(ctx)
		}
		names, err := s.agents.ListTools(ctx, subject, token)
		if err != nil {
			return s.storeError(ctx, req.requestID, err)
		}
		tools := make([]mcpTool, 0, len(names))
		for _, tool := range mcpTools {
			if slices.Contains(names, tool.Name) {
				tools = append(tools, tool)
			}
		}
		return r.reply(ctx, map[string]any{"tools": tools})
	case "tools/call":
		call, ok := r.toolCall()
		if !ok {
			return r.invalidParams(ctx)
		}
		if call.Name == "ask_human" || call.Name == "comment_add" || call.Name == "record_patch" || call.Name == "record_transition" {
			return s.mcpWrite(ctx, req.requestID, subject, token, r, call)
		}
		input := workitemkit.ToolReadInput{Tool: call.Name}
		if json.Unmarshal(call.Arguments, &input) != nil {
			return r.invalidParams(ctx)
		}
		result, err := s.agents.ReadTool(ctx, subject, token, input)
		return s.mcpToolResult(ctx, req.requestID, r, result, err)
	default:
		return r.fail(ctx, -32601, "Method not found")
	}
}

func decodeMCPRequest(raw []byte, r *mcpRequest) bool {
	if validateObjectProperties(raw, "jsonrpc", "id", "method", "params") != nil ||
		json.Unmarshal(raw, r) != nil || r.Version != "2.0" || r.Method == "" {
		return false
	}
	if r.Params == nil {
		r.Params = json.RawMessage("{}")
	}
	if r.Method == "notifications/initialized" {
		return r.ID == nil
	}
	var n int64
	return len(r.ID) != 0 && (r.ID[0] == '"' || json.Unmarshal(r.ID, &n) == nil)
}

// Reserved protocol metadata is never passed to the business operation.
func (r mcpRequest) validParams(keys ...string) bool {
	var meta struct {
		Meta json.RawMessage `json:"_meta"`
	}
	return validateObjectProperties(r.Params, append(keys, "_meta")...) == nil &&
		json.Unmarshal(r.Params, &meta) == nil && (meta.Meta == nil || validateObject(meta.Meta) == nil)
}

func (r mcpRequest) initialize(ctx kratoshttp.Context) error {
	var params struct {
		Version      string                         `json:"protocolVersion"`
		Capabilities json.RawMessage                `json:"capabilities"`
		Client       struct{ Name, Version string } `json:"clientInfo"`
	}
	if !r.validParams("protocolVersion", "capabilities", "clientInfo") || json.Unmarshal(r.Params, &params) != nil ||
		params.Version == "" || params.Client.Name == "" || params.Client.Version == "" || validateObject(params.Capabilities) != nil {
		return r.invalidParams(ctx)
	}
	return r.reply(ctx, map[string]any{
		"protocolVersion": mcpProtocol,
		"capabilities":    map[string]any{"tools": struct{}{}},
		"serverInfo":      map[string]string{"name": "aster", "version": "1"},
	})
}

func (s service) mcpToolResult(ctx kratoshttp.Context, requestID string, r mcpRequest, result any, err error) error {
	if err != nil {
		public, ok := errs.As(err)
		if !ok || public.Status >= 500 {
			logRequestFailure(ctx, "MCP request failed", requestID, err)
			return r.fail(ctx, -32603, "Internal error")
		}
		if public.Status == 401 || public.Status == 403 {
			return s.storeError(ctx, requestID, err)
		}
		captureAccessLogErrorCode(ctx, public.Code)
		result = map[string]string{"code": public.Code}
	}
	data, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		return r.fail(ctx, -32603, "Internal error")
	}
	return r.reply(ctx, map[string]any{
		"content":           []map[string]string{{"type": "text", "text": string(data)}},
		"structuredContent": json.RawMessage(data),
		"isError":           err != nil,
	})
}

type mcpTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema mcpInputSchema `json:"inputSchema"`
}

type mcpInputSchema struct {
	Type                 string         `json:"type"`
	Properties           map[string]any `json:"properties"`
	Required             []string       `json:"required"`
	AdditionalProperties bool           `json:"additionalProperties"`
}

var mcpTools = []mcpTool{
	{"record_read", "Read a visible work item and selected fields in this project.", mcpInputSchema{
		Type: "object", Required: []string{"recordId"}, Properties: map[string]any{
			"recordId": map[string]string{"type": "string", "format": "uuid"},
			"fields":   map[string]any{"type": "array", "items": map[string]string{"type": "string"}, "maxItems": 50, "uniqueItems": true},
		},
	}},
	{"record_search", "Search visible work items in this project.", mcpInputSchema{
		Type: "object", Required: []string{"query"}, Properties: map[string]any{
			"query":  map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
			"cursor": map[string]string{"type": "string"},
			"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "default": 20},
		},
	}},
	{"comment_read", "Read comments on a visible work item in this project.", mcpInputSchema{
		Type: "object", Required: []string{"recordId"}, Properties: map[string]any{
			"recordId": map[string]string{"type": "string", "format": "uuid"},
			"cursor":   map[string]string{"type": "string"},
			"limit":    map[string]any{"type": "integer", "minimum": 1, "maximum": 50, "default": 20},
		},
	}},
	{"comment_add", "Append a comment to this run's work item.", mcpInputSchema{
		Type: "object", Required: []string{"operationId", "body"}, Properties: map[string]any{
			"operationId": mcpKeySchema, "body": map[string]string{"type": "string"},
		},
	}},
	{"record_patch", "Set ordinary fields on this run's work item in execute mode.", mcpInputSchema{
		Type: "object", Required: []string{"operationId", "values", "workItemRevision"}, Properties: map[string]any{
			"operationId": mcpKeySchema, "values": map[string]any{"type": "object", "minProperties": 1},
			"workItemRevision": map[string]string{"type": "string"},
		},
	}},
	{"record_transition", "Move this run's work item along a project-approved review edge in execute mode.", mcpInputSchema{
		Type: "object", Required: []string{"operationId", "to", "workItemRevision"}, Properties: map[string]any{
			"operationId": mcpKeySchema, "to": map[string]string{"type": "string"}, "form": map[string]string{"type": "object"},
			"workItemRevision": map[string]string{"type": "string"},
		},
	}},
	{"ask_human", "Ask the triggerer and stop immediately. Success releases this attempt.", mcpInputSchema{
		Type: "object", Required: []string{"operationId", "question"}, Properties: map[string]any{
			"operationId": mcpKeySchema, "question": map[string]string{"type": "string"},
		},
	}},
}

var mcpKeySchema = map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": "Stable key for one logical operation. Reuse it on retries."}

type mcpCall struct {
	Name      string
	Arguments json.RawMessage
}

// Use the same per-tool property allowlist for discovery and execution.
// No generic tools/call dispatch to the member HTTP API is permitted.
func (r mcpRequest) toolCall() (mcpCall, bool) {
	var call mcpCall
	if !r.validParams("name", "arguments") || json.Unmarshal(r.Params, &call) != nil {
		return call, false
	}
	for _, tool := range mcpTools {
		if call.Name != tool.Name {
			continue
		}
		schema := tool.InputSchema
		var args map[string]json.RawMessage
		if validateObjectProperties(call.Arguments, slices.Collect(maps.Keys(schema.Properties))...) != nil ||
			json.Unmarshal(call.Arguments, &args) != nil {
			return call, false
		}
		for _, key := range schema.Required {
			if args[key] == nil {
				return call, false
			}
		}
		var limit int
		if raw := args["limit"]; raw != nil && (json.Unmarshal(raw, &limit) != nil || limit < 1 || limit > 50) {
			return call, false
		}
		for _, key := range []string{"values", "form"} {
			if raw := args[key]; raw != nil && (raw[0] != '{' || !validToolFields(raw, 0)) {
				return call, false
			}
		}
		return call, true
	}
	return call, false
}

// Field maps are keyed by project definitions. Reject ambiguous nested
// objects before a typed field decoder could collapse duplicate keys.
func validToolFields(raw json.RawMessage, depth int) bool {
	if depth > 8 {
		return false
	}
	switch raw[0] {
	case '{':
		count := 0
		return validateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
			count++
			if depth == 0 && (count > 50 || !validIdentifier(name)) {
				return errInvalidAgentBody
			}
			if !validToolFields(value, depth+1) {
				return errInvalidAgentBody
			}
			return nil
		}) == nil
	case '[':
		var values []json.RawMessage
		if json.Unmarshal(raw, &values) != nil {
			return false
		}
		for _, value := range values {
			if !validToolFields(value, depth+1) {
				return false
			}
		}
	case 'n':
		return false
	}
	return true
}

func (s service) mcpWrite(ctx kratoshttp.Context, requestID string, subject authz.Subject, token string, r mcpRequest, call mcpCall) error {
	var input struct {
		OperationID string
		Question    string
		workitemkit.ToolWriteInput
	}
	if json.Unmarshal(call.Arguments, &input) != nil || !validIdentifier(input.OperationID) {
		return r.invalidParams(ctx)
	}
	if call.Name == "ask_human" {
		out, err := s.agents.Ask(ctx, subject, token, input.OperationID, subject.ProjectID(), subject.RunID(), agent.AskInput{Question: input.Question})
		return s.mcpToolResult(ctx, requestID, r, out, err)
	}
	input.Tool = call.Name
	out, err := s.agents.WriteTool(ctx, subject, token, input.OperationID, input.ToolWriteInput)
	return s.mcpToolResult(ctx, requestID, r, out, err)
}
