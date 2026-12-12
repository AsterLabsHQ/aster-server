package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	identityapi "ones.local/backend/internal/api/identity"
	"ones.local/backend/internal/domain/agent"
	"ones.local/backend/internal/domain/identity"
)

// Called with a real, rotated R. All requests (including protocol discovery)
// must go through the tenant and run credential checks.
func assertAgentMCP(t *testing.T, tls *httptest.Server, host, token, record, oldToken, runtime, member string) {
	t.Helper()
	call := func(body string, status int, change ...func(*http.Request)) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, tls.URL+"/mcp", strings.NewReader(body))
		must(t, err)
		req.Host = host
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2025-11-25")
		for _, apply := range change {
			apply(req)
		}
		resp, err := tls.Client().Do(req)
		must(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		must(t, err)
		if resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" ||
			bytes.Contains(data, []byte("aru1_")) || bytes.Contains(data, []byte("Private note")) {
			t.Fatalf("MCP returned HTTP %d, expected %d, or leaked data", resp.StatusCode, status)
		}
		if status == 202 && len(data) != 0 {
			t.Fatal("notification response must be empty")
		}
		if status == 200 && (!json.Valid(data) || !bytes.Contains(data, []byte(`"jsonrpc":"2.0"`))) {
			t.Fatal("expected JSON-RPC 2.0")
		}
		return string(data)
	}
	const ping = `{"jsonrpc":"2.0","id":"p","method":"ping"}`
	call("", 405, func(r *http.Request) {
		r.Method = http.MethodGet
		r.Header.Del("Authorization")
	})
	for _, auth := range []string{"Bearer " + oldToken, "Bearer " + runtime, member} {
		call(ping, 401, func(r *http.Request) { r.Header.Set("Authorization", auth) })
	}
	call(ping, 401, func(r *http.Request) { r.Host = orgTestHost("other") })
	call(ping, 401, func(r *http.Request) { r.Header.Add("Authorization", member) })
	call(ping, 401, func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "session", Value: "other"}) })
	call(ping, 403, func(r *http.Request) { r.Header.Set("Origin", "https://other.example") })
	call(ping, 403, func(r *http.Request) {
		r.Header.Add("Origin", "https://"+host)
		r.Header.Add("Origin", "https://other.example")
	})
	call(ping, 400, func(r *http.Request) { r.Header.Del("MCP-Protocol-Version") })
	call(ping, 400, func(r *http.Request) { r.Header.Add("MCP-Protocol-Version", "2024-11-05") })
	call(ping, 400, func(r *http.Request) { r.URL.RawQuery = "tenant=other" })
	call(ping, 415, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") })
	call(strings.Repeat(" ", 65537), 413)
	init := call(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"test","version":"1"},"capabilities":{}}}`,
		200, func(r *http.Request) { r.Header.Del("MCP-Protocol-Version") })
	if !strings.Contains(init, `"protocolVersion":"2025-11-25"`) {
		t.Fatal("missing protocol negotiation")
	}
	call(`{"jsonrpc":"2.0","method":"notifications/initialized"}`, 202)
	if !strings.Contains(call(ping, 200, func(r *http.Request) { r.Header.Set("Origin", "https://"+host) }), `"id":"p"`) {
		t.Fatal("ping did not preserve its ID")
	}
	list := call(`{"jsonrpc":"2.0","method":"tools/list","id":2}`, 200)
	for _, name := range []string{"record_read", "record_search", "comment_read", "ask_human", "comment_add"} {
		if !strings.Contains(list, `"name":"`+name+`"`) {
			t.Fatalf("tools/list omitted %s", name)
		}
	}
	if strings.Contains(list, "record_transition") || strings.Contains(list, "record_patch") {
		t.Fatal("consulting runs cannot edit fields or transition")
	}

	const prefix = `{"jsonrpc":"2.0","method":"tools/call","id":3,"params":`
	for body, want := range map[string]string{
		prefix + `{"name":"record_patch","arguments":{"operationId":"x","workItemRevision":"v","values":{"x\u0000":1}}}}`: "-32602",
		prefix + `{"name":"comment_add","arguments":{"idempotencyKey":"x","body":"text"}}}`:                               "-32602",
		prefix + `{"name":"record_delete","arguments":{"operationId":"x"}}}`:                                              "-32602",
		`{`:  "-32700",
		`[]`: "-32600",
		`{"jsonrpc":"2.0","method":"ping","id":null}`:                                                                                                 "-32600",
		`{"jsonrpc":"2.0","method":"ping","id":1,"method":"tools/list"}`:                                                                              "-32600",
		`{"jsonrpc":"2.0","method":"resources/read","id":1}`:                                                                                          "-32601",
		prefix + `{"name":"record_patch","arguments":{}}}`:                                                                                            "-32602",
		prefix + `{"name":"comment_add","arguments":{"body":"text"}}}`:                                                                                "-32602",
		prefix + `{"name":"comment_add","arguments":{"operationId":"x","body":"text","recordId":"other"}}}`:                                           "-32602",
		prefix + `{"name":"comment_add","arguments":{"operationId":"x","body":"text","mentionMemberIds":[]}}}`:                                        "-32602",
		prefix + `{"name":"ask_human","arguments":{"operationId":"x","question":"q","runId":"other"}}}`:                                               "-32602",
		prefix + `{"name":"record_patch","arguments":{"operationId":"x","workItemRevision":"v","values":{"name":1,"name":2}}}}`:                       "-32602",
		prefix + `{"name":"record_patch","arguments":{"operationId":"x","workItemRevision":"v","values":{"name":null}}}}`:                             "-32602",
		prefix + `{"name":"record_transition","arguments":{"operationId":"x","workItemRevision":"v","to":"review","form":{"name":[{"a":0,"a":1}]}}}}`: "-32602",
		prefix + `{"name":"record_transition","arguments":{"operationId":"x","workItemRevision":"v","to":"review","selectedRefs":[]}}}`:               "-32602",
		prefix + `{"name":"record_read","arguments":{"recordId":"x","projectId":"other"}}}`:                                                           "-32602",
		prefix + `{"name":"record_search","arguments":{"query":"x","Query":"y"}}}`:                                                                    "-32602",
		prefix + `{"name":"record_search","arguments":{"query":"x","limit":0}}}`:                                                                      "-32602",
		prefix + `{"name":"record_search","arguments":{"query":"x","query":"y"}}}`:                                                                    "-32602",
		prefix + `{"name":"comment_read","arguments":{"recordId":"r","fields":["x"]}}}`:                                                               "-32602",
	} {
		if !strings.Contains(call(body, 200), `"code":`+want) {
			t.Fatalf("expected RPC error %s for %s", want, body)
		}
	}
	bad := call(prefix+`{"name":"record_read","arguments":{"recordId":"bad"}}}`, 200)
	if !strings.Contains(bad, `"isError":true`) || !strings.Contains(bad, "invalid_arguments") {
		t.Fatal("tool error did not use a stable code")
	}
	question := call(prefix+`{"name":"ask_human","arguments":{"operationId":"ask","question":""}}}`, 200)
	if !strings.Contains(question, "invalid_question") {
		t.Fatal("MCP must reuse the question command")
	}
	var read struct {
		Result struct {
			StructuredContent struct {
				Record struct{ WorkItemRevision string }
			}
		}
	}
	must(t, json.Unmarshal([]byte(call(prefix+`{"name":"record_read","arguments":{"recordId":"`+record+`"}}}`, 200)), &read))
	revision := read.Result.StructuredContent.Record.WorkItemRevision
	if revision == "" {
		t.Fatal("record_read missing scoped work item revision")
	}
	// A tool omitted from discovery must also reject direct invocation.
	call(prefix+`{"name":"record_patch","arguments":{"operationId":"edit","workItemRevision":"`+revision+`","values":{"rank-world":2}}}}`, 403)
	call(prefix+`{"name":"record_transition","arguments":{"operationId":"move","workItemRevision":"`+revision+`","to":"released"}}}`, 403)
	for params, want := range map[string]string{
		`{"name":"record_read","arguments":{"recordId":"` + record + `","fields":["rank-world"]}}`: `"rank-world"`,
		`{"name":"record_search","arguments":{"query":"Breakdown","limit":1}}`:                     record,
		`{"name":"comment_read","arguments":{"recordId":"` + record + `","limit":1}}`:              "MCP reference",
	} {
		got := call(prefix+params+"}", 200)
		if !strings.Contains(got, want) || !strings.Contains(got, `"isError":false`) || !strings.Contains(got, `"structuredContent"`) {
			t.Fatalf("tool %s failed to return authorized data: %s", params, got)
		}
	}
	add := prefix + `{"name":"comment_add","arguments":{"operationId":"append","body":"MCP draft"}}}`
	first := call(add, 200)
	if !strings.Contains(first, `"commentId"`) || !strings.Contains(first, `"eventId"`) ||
		strings.Contains(first, "MCP draft") || first != call(add, 200) {
		t.Fatalf("missing or unstable comment receipt: %s", first)
	}
	if !strings.Contains(call(strings.Replace(add, "MCP draft", "different", 1), 200), "idempotency_conflict") {
		t.Fatal("conflicting MCP retry was accepted")
	}
}

// Configure a single grant through the administrator API before starting a
// consult. Use a separate principal so the triggerer remains a normal editor.
func assertAgentProjectPolicy(t *testing.T, world authzWorkItemWorld, member string) {
	t.Helper()
	ctx, project := world.ctx, world.project.ID
	admin := identityTestSubject(t, world.admin)
	manager := authzWorldResult(world.identity.CreateTenantMember(ctx, admin, "manager", identity.CreateTenantMemberInput{
		Kind: "human", Name: "Policy admin", Login: "policy-admin",
	})).require(t)
	authzWorldResult(world.definitions.SetSpaceMember(ctx, world.adminActor, world.project.SpaceID, manager.ID, "member")).require(t)
	authzWorldResult(world.definitions.SetProjectMember(ctx, world.adminActor, project, manager.ID, "admin")).require(t)
	setup := authzWorldResult(world.identity.IssuePasswordSetup(ctx, admin, manager.ID)).require(t)
	session := authzWorldResult(world.identity.CompleteMemberPasswordSetup(ctx, world.admin.TenantID, setup.Token, "policy fixture password")).require(t)
	group := authzWorldResult(world.identity.CreateTenantPermissionGroup(ctx, admin, "group", identity.CreateTenantPermissionGroupInput{
		Name: "Agents allowed to comment", MemberIDs: []string{member},
	})).require(t)
	path := "/open/v1/projects/" + project + "/agents/" + member + "/policy"
	origin, err := orgHostForFixture(ctx, world.identity, world.admin.TenantID)
	must(t, err)
	get := func() agent.ProjectPolicy {
		t.Helper()
		return configurationHTTPDecode[agent.ProjectPolicy](world.http, "GET", path, world.owner, nil, 200)
	}
	if p := get(); p.Revision != 0 || len(p.WriteGroups) != 0 || len(p.Edges) != 0 {
		t.Fatal("an unconfigured agent can write")
	}
	world.http.expectProblem("GET", path, world.reader, nil, 403, "project_admin_required")
	world.http.expectProblem("PUT", path, world.owner, nil, 403, "session_required")
	put := func(key, body string, status int, change ...func(*http.Request)) agent.ProjectPolicy {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, world.http.server.URL+path, strings.NewReader(body))
		must(t, err)
		req.AddCookie(&http.Cookie{Name: identityapi.SessionCookieName(true), Value: session.Token})
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://"+origin)
		req.Header.Set("X-CSRF-Token", identityapi.MemberSessionCSRF(session.Token))
		req.Header.Set("Idempotency-Key", key)
		for _, apply := range change {
			apply(req)
		}
		resp, err := world.http.server.Client().Do(req)
		must(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		must(t, err)
		if resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("policy HTTP %d, expected %d: %s", resp.StatusCode, status, data)
		}
		var p agent.ProjectPolicy
		must(t, json.Unmarshal(data, &p))
		return p
	}
	body := `{"expectedRevision":0,"writeGroups":{"comment":["` + group.ID + `"]},"edges":[]}`
	put("save", body, 403, func(r *http.Request) { r.Header.Del("Origin") })
	put("save", body, 403, func(r *http.Request) { r.Header.Del("X-CSRF-Token") })
	put("save", body, 400, func(r *http.Request) { r.Header.Del("Idempotency-Key") })
	put("save", body, 400, func(r *http.Request) { r.URL.RawQuery = "projectId=other" })
	for _, invalid := range []string{
		strings.Replace(body, `"comment":`, `"comment":[],"comment":`, 1),
		strings.Replace(body, `"comment":`, `"attachments":`, 1),
		strings.Replace(body, `"edges":[]`, `"edges":null`, 1),
		strings.Replace(body, `"edges":[]`, `"edges":[{"typeId":"ticket-world","flowConfigRevision":1,"from":"queued","to":"released"}]`, 1),
		strings.Replace(body, `"edges":[]`, `"edges":[{"typeId":"ticket-world","flowKey":"","flowConfigRevision":1,"from":"queued","to":"released"}]`, 1),
	} {
		put("save", invalid, 400)
	}
	if put("save", body, 200).Revision != 1 || put("save", body, 200).Revision != 1 || get().Revision != 1 {
		t.Fatal("policy replay changed revision")
	}
	put("stale", body, 409)
}
