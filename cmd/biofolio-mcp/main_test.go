package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPDiscoveryOverStdio(t *testing.T) {
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list","params":{}}`,
		`{"jsonrpc":"2.0","id":4,"method":"prompts/list","params":{}}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := (&bridge{base: "http://127.0.0.1:1"}).loop(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("got %d responses: %s", len(lines), out.String())
	}
	for _, line := range lines {
		var response rpcResponse
		if err := json.Unmarshal([]byte(line), &response); err != nil || response.Error != nil || response.Result == nil {
			t.Fatalf("bad response: %s", line)
		}
	}
}

func TestMCPRejectsPublicURL(t *testing.T) {
	t.Setenv("BIOFOLIO_URL", "https://example.com/biology")
	if _, err := newBridge(); err == nil {
		t.Fatal("public HTTPS URL should be rejected")
	}
}

const testMCPToken = "biofolio-test-token-0123456789"

func postMCP(t *testing.T, client *http.Client, endpoint, token, contentType, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func TestHTTPMCPRequiresBearerAndPostOnly(t *testing.T) {
	srv := httptest.NewServer(httpMCPHandler(&bridge{base: "http://127.0.0.1:1"}, testMCPToken))
	defer srv.Close()

	resp, _ := postMCP(t, srv.Client(), srv.URL+"/mcp", "", "application/json", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Bearer") {
		t.Fatalf("missing credential was not rejected: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	resp, _ = postMCP(t, srv.Client(), srv.URL+"/mcp", "wrong-token", "application/json", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong credential was not rejected: %d", resp.StatusCode)
	}
	resp, _ = postMCP(t, srv.Client(), srv.URL+"/mcp", testMCPToken, "text/plain", `{}`)
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("non-JSON request was not rejected: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+testMCPToken)
	getResp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp should be 405, got %d", getResp.StatusCode)
	}
	health, err := srv.Client().Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	health.Body.Close()
	if health.StatusCode != http.StatusOK {
		t.Fatalf("healthz status %d", health.StatusCode)
	}
}

func TestHTTPMCPDiscoveryAndToolCall(t *testing.T) {
	backendCalls := 0
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backendCalls++
		if r.Method != http.MethodPost || r.URL.Path != "/library/agent/read" {
			t.Fatalf("unexpected backend request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Cookie") != "biology_session=test-session" || r.Header.Get("X-Biology-Library") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			t.Fatalf("backend auth headers missing: %v", r.Header)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["kind"] != "get_question" || body["target"] != "q-a" {
			t.Fatalf("unexpected backend body: %v %v", body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true,"data":{"recordId":"paper-synth","question":{"id":"q-a","stem":"光合作用发生在叶绿体"}}}`)
	}))
	defer backend.Close()
	b := &bridge{base: backend.URL, cookie: "test-session", client: backend.Client()}
	srv := httptest.NewServer(httpMCPHandler(b, testMCPToken))
	defer srv.Close()
	endpoint := srv.URL + "/mcp"
	cases := []struct {
		method string
		body   string
		check  string
	}{
		{"initialize", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, "biofolio-mcp"},
		{"tools/list", `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`, "get_question"},
		{"resources/list", `{"jsonrpc":"2.0","id":3,"method":"resources/list","params":{}}`, "biofolio://exams"},
		{"prompts/list", `{"jsonrpc":"2.0","id":4,"method":"prompts/list","params":{}}`, "review-rubric"},
		{"tools/call", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"get_question","arguments":{"target":"q-a"}}}`, "光合作用发生在叶绿体"},
	}
	for _, tc := range cases {
		resp, data := postMCP(t, srv.Client(), endpoint, testMCPToken, "application/json", tc.body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status %d: %s", tc.method, resp.StatusCode, data)
		}
		var rpc rpcResponse
		if err := json.Unmarshal(data, &rpc); err != nil || rpc.Error != nil || rpc.Result == nil {
			t.Fatalf("%s bad response: %s", tc.method, data)
		}
		if !strings.Contains(string(data), tc.check) {
			t.Fatalf("%s response missing %q: %s", tc.method, tc.check, data)
		}
		if strings.Contains(string(data), "test-session") || strings.Contains(string(data), testMCPToken) {
			t.Fatalf("%s response leaked credential: %s", tc.method, data)
		}
	}
	if backendCalls != 1 {
		t.Fatalf("expected one backend tool call, got %d", backendCalls)
	}
	resp, data := postMCP(t, srv.Client(), endpoint, testMCPToken, "application/json", `{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`)
	if resp.StatusCode != http.StatusAccepted || len(data) != 0 {
		t.Fatalf("notification should return 202 empty, got %d %q", resp.StatusCode, data)
	}
}

func TestHTTPMCPListenAndTokenValidation(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:18766", "localhost:18766", "[::1]:18766", "192.168.1.20:18766"} {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || !safeListenHost(host) {
			t.Fatalf("safe address rejected %s: %v", addr, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:18766", "8.8.8.8:18766", "example.com:18766"} {
		host, _, _ := net.SplitHostPort(addr)
		if safeListenHost(host) {
			t.Fatalf("unsafe address accepted: %s", addr)
		}
	}
	b := &bridge{base: "http://127.0.0.1:1"}
	if err := serveHTTPMCP(b, "0.0.0.0:18766", testMCPToken); err == nil {
		t.Fatal("wildcard listen should be rejected")
	}
	if err := serveHTTPMCP(b, "127.0.0.1:18766", "short"); err == nil {
		t.Fatal("short token should be rejected")
	}
	t.Setenv("BIOFOLIO_URL", "http://192.168.1.20:18765/biology")
	if _, err := newBridge(); err != nil {
		t.Fatalf("private HTTP backend should be allowed: %v", err)
	}
}

func TestMCPReleaseStatusResourceAndRubricTool(t *testing.T) {
	var kinds []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/library/agent/read" {
			t.Fatalf("unexpected backend request: %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		kind, _ := body["kind"].(string)
		kinds = append(kinds, kind)
		w.Header().Set("Content-Type", "application/json")
		switch kind {
		case "get_release_status":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"version":"v0.10.9","rollbackAvailable":true}}`)
		case "get_rubric":
			if body["target"] != "q-a" {
				t.Fatalf("unexpected rubric target: %v", body["target"])
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"rubric":"新评分细则","rubricSource":"agent","originalRubric":"旧评分细则"}}`)
		default:
			t.Fatalf("unexpected read kind: %v", body["kind"])
		}
	}))
	defer backend.Close()
	b := &bridge{base: backend.URL, client: backend.Client()}
	res, code, err := b.call("resources/read", json.RawMessage(`{"uri":"biofolio://release/status"}`))
	if err != nil || code != 0 {
		t.Fatalf("release status resource failed: code=%d err=%v", code, err)
	}
	if !strings.Contains(mustJSON(res), "v0.10.9") {
		t.Fatalf("release status response missing version: %s", mustJSON(res))
	}
	res, code, err = b.call("tools/call", json.RawMessage(`{"name":"get_rubric","arguments":{"target":"q-a"}}`))
	if err != nil || code != 0 || !strings.Contains(mustJSON(res), "新评分细则") {
		t.Fatalf("get_rubric tool failed: code=%d err=%v res=%s", code, err, mustJSON(res))
	}
	if strings.Join(kinds, ",") != "get_release_status,get_rubric" {
		t.Fatalf("unexpected backend kinds: %v", kinds)
	}
	_, code, err = b.call("resources/read", json.RawMessage(`{"uri":"biofolio://unknown/x"}`))
	if err == nil || code != -32602 {
		t.Fatalf("unknown resource should be rejected: code=%d err=%v", code, err)
	}
}
