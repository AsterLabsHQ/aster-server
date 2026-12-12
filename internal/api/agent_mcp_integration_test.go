package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
	for _, name := range []string{"record_read", "record_search", "comment_read"} {
		if !strings.Contains(list, `"name":"`+name+`"`) {
			t.Fatalf("tools/list omitted %s", name)
		}
	}
	if strings.Contains(list, "ask_human") || strings.Contains(list, "record_patch") {
		t.Fatal("non-MCP tool disclosed")
	}

	const prefix = `{"jsonrpc":"2.0","method":"tools/call","id":3,"params":`
	for body, want := range map[string]string{
		`{`:  "-32700",
		`[]`: "-32600",
		`{"jsonrpc":"2.0","method":"ping","id":null}`:                                       "-32600",
		`{"jsonrpc":"2.0","method":"ping","id":1,"method":"tools/list"}`:                    "-32600",
		`{"jsonrpc":"2.0","method":"resources/read","id":1}`:                                "-32601",
		prefix + `{"name":"record_patch","arguments":{}}}`:                                  "-32602",
		prefix + `{"name":"comment_add","arguments":{"body":"text"}}}`:                      "-32602",
		prefix + `{"name":"record_read","arguments":{"recordId":"x","projectId":"other"}}}`: "-32602",
		prefix + `{"name":"record_search","arguments":{"query":"x","Query":"y"}}}`:          "-32602",
		prefix + `{"name":"record_search","arguments":{"query":"x","limit":0}}}`:            "-32602",
		prefix + `{"name":"record_search","arguments":{"query":"x","query":"y"}}}`:          "-32602",
		prefix + `{"name":"comment_read","arguments":{"recordId":"r","fields":["x"]}}}`:     "-32602",
	} {
		if !strings.Contains(call(body, 200), `"code":`+want) {
			t.Fatalf("expected RPC error %s for %s", want, body)
		}
	}
	bad := call(prefix+`{"name":"record_read","arguments":{"recordId":"bad"}}}`, 200)
	if !strings.Contains(bad, `"isError":true`) || !strings.Contains(bad, "invalid_arguments") {
		t.Fatal("tool error did not use a stable code")
	}
	for params, want := range map[string]string{
		`{"name":"record_read","arguments":{"recordId":"` + record + `"}}`:            `"workItemRevision"`,
		`{"name":"record_search","arguments":{"query":"Breakdown","limit":1}}`:        record,
		`{"name":"comment_read","arguments":{"recordId":"` + record + `","limit":1}}`: "MCP reference",
	} {
		got := call(prefix+params+"}", 200)
		if !strings.Contains(got, want) || !strings.Contains(got, `"isError":false`) || !strings.Contains(got, `"structuredContent"`) {
			t.Fatalf("tool %s failed to return authorized data: %s", params, got)
		}
	}
}
