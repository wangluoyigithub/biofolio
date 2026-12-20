package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func aiSSERequest(t *testing.T, endpoint, accept, body string, shared aiShared) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv("BIOLOGY_AI_ENDPOINT", endpoint)
	r := httptest.NewRequest(http.MethodPost, "/library/ai", bytes.NewBufferString(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Biology-AI-Endpoint", endpoint)
	if accept != "" {
		r.Header.Set("Accept", accept)
	}
	r.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()
	serveLibraryAI(w, r, shared)
	return w
}

// extractedEvents parses event/data pairs from an SSE body.
func extractedEvents(body string) []struct{ Event, Data string } {
	var out []struct{ Event, Data string }
	blocks := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n\n")
	for _, block := range blocks {
		eventName := ""
		var data []string
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "event:") {
				eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				value := strings.TrimPrefix(line, "data:")
				value = strings.TrimPrefix(value, " ")
				data = append(data, value)
			}
		}
		if eventName != "" || len(data) > 0 {
			out = append(out, struct{ Event, Data string }{eventName, strings.Join(data, "\n")})
		}
	}
	return out
}

func eventDataByName(body, name string) []string {
	var out []string
	for _, ev := range extractedEvents(body) {
		if ev.Event == name {
			out = append(out, ev.Data)
		}
	}
	return out
}

func TestLibraryAISSEAggregatesContentWithoutReasoning(t *testing.T) {
	var upstreamBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &upstreamBody)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, ": upstream ping\n\n")
		io.WriteString(w, "data: {\"model\":\"m-sse\",\"choices\":[{\"delta\":{\"reasoning_content\":\"内部思考不应输出\"}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"也忽略\"}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"items\\\":\"}}]}\n\n")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"[1,2]}\"}}]}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	w := aiSSERequest(t, upstream.URL, "text/event-stream", `{"model":"m-sse","stream":false,"messages":[]}`, aiShared{Key: "k"})
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type=%q", ct)
	}
	if w.Header().Get("Cache-Control") != "no-cache" || w.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatalf("missing SSE headers: %v", w.Header())
	}
	if !strings.HasPrefix(w.Body.String(), ": connected\n\n") {
		t.Fatalf("missing connected preamble: %q", w.Body.String())
	}
	if up, ok := upstreamBody["stream"].(bool); !ok || !up {
		t.Fatalf("upstream did not receive stream:true: %v", upstreamBody["stream"])
	}
	done := eventDataByName(w.Body.String(), "done")
	if len(done) != 1 {
		t.Fatalf("done events=%v body=%s", done, w.Body.String())
	}
	var payload aiDonePayload
	if err := json.Unmarshal([]byte(done[0]), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Content != `{"items":[1,2]}` {
		t.Fatalf("content=%q", payload.Content)
	}
	if payload.Model != "m-sse" {
		t.Fatalf("model=%q", payload.Model)
	}
	if strings.Contains(done[0], "内部思考") || strings.Contains(done[0], "也忽略") {
		t.Fatalf("reasoning leaked into done: %s", done[0])
	}
	if len(eventDataByName(w.Body.String(), "error")) != 0 {
		t.Fatalf("unexpected error event: %s", w.Body.String())
	}
}

func TestLibraryAISSEKeepaliveDuringSlowUpstream(t *testing.T) {
	old := aiKeepaliveInterval
	aiKeepaliveInterval = 20 * time.Millisecond
	defer func() { aiKeepaliveInterval = old }()

	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-time.After(3 * time.Second):
		}
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"迟到的答案\"}}]}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
		w.(http.Flusher).Flush()
	}))
	defer upstream.Close()
	t.Setenv("BIOLOGY_AI_ENDPOINT", upstream.URL)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveLibraryAI(w, r, aiShared{Key: "k"})
	}))
	defer proxy.Close()

	req, _ := http.NewRequest(http.MethodPost, proxy.URL, bytes.NewBufferString(`{"model":"m","stream":true,"messages":[]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Biology-AI-Endpoint", upstream.URL)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type=%q", ct)
	}

	lines := make(chan string, 64)
	go func() {
		reader := bufio.NewReader(resp.Body)
		for {
			line, err := reader.ReadString('\n')
			if line != "" {
				lines <- line
			}
			if err != nil {
				close(lines)
				return
			}
		}
	}()
	sawConnected, sawKeepalive := false, false
	timeout := time.After(2 * time.Second)
	for !(sawConnected && sawKeepalive) {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatal("stream ended before keepalive")
			}
			if strings.TrimSpace(line) == ": connected" {
				sawConnected = true
			}
			if strings.TrimSpace(line) == ": keepalive" {
				sawKeepalive = true
			}
		case <-timeout:
			t.Fatalf("keepalive not flushed in time (connected=%v keepalive=%v)", sawConnected, sawKeepalive)
		}
	}
	close(release)

	var rest strings.Builder
	timeout = time.After(2 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				goto finished
			}
			rest.WriteString(line)
			if strings.Contains(rest.String(), "event: done") {
				goto finished
			}
		case <-timeout:
			t.Fatal("done event not received after upstream replied")
		}
	}
finished:
	if !strings.Contains(rest.String(), "迟到的答案") {
		t.Fatalf("done payload missing: %s", rest.String())
	}
}

func TestLibraryAISSEUpstreamNon2xx(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"invalid api key"}}`)
	}))
	defer upstream.Close()
	w := aiSSERequest(t, upstream.URL, "text/event-stream", `{"model":"m","messages":[]}`, aiShared{Key: "k"})
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("expected SSE channel, got status=%d ct=%q", w.Code, w.Header().Get("Content-Type"))
	}
	errs := eventDataByName(w.Body.String(), "error")
	if len(errs) != 1 {
		t.Fatalf("error events=%v body=%s", errs, w.Body.String())
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(errs[0]), &payload); err != nil {
		t.Fatal(err)
	}
	msg := payload["error"]
	if !strings.Contains(msg, "AI 服务返回 401") || !strings.Contains(msg, "invalid api key") {
		t.Fatalf("error message=%q", msg)
	}
	if len(eventDataByName(w.Body.String(), "done")) != 0 {
		t.Fatalf("unexpected done event: %s", w.Body.String())
	}
}

func TestLibraryAISSEMidstreamDisconnectIsNotSuccess(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"截断的半成品\"}}]}\n\n")
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer upstream.Close()
	w := aiSSERequest(t, upstream.URL, "text/event-stream", `{"model":"m","stream":true,"messages":[]}`, aiShared{Key: "k"})
	body := w.Body.String()
	if len(eventDataByName(body, "done")) != 0 {
		t.Fatalf("truncated stream reported as done: %s", body)
	}
	errs := eventDataByName(body, "error")
	if len(errs) != 1 {
		t.Fatalf("error events=%v body=%s", errs, body)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(errs[0]), &payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload["error"], "中断") || !strings.Contains(payload["error"], "重试") {
		t.Fatalf("error message=%q", payload["error"])
	}
}

func TestLibraryAISSEUpstreamErrorMidstream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"部分\"}}]}\n\n")
		io.WriteString(w, "data: {\"error\":{\"message\":\"quota exceeded\"}}\n\n")
	}))
	defer upstream.Close()
	w := aiSSERequest(t, upstream.URL, "text/event-stream", `{"model":"m","stream":true,"messages":[]}`, aiShared{Key: "k"})
	body := w.Body.String()
	if len(eventDataByName(body, "done")) != 0 {
		t.Fatalf("upstream error reported as done: %s", body)
	}
	errs := eventDataByName(body, "error")
	if len(errs) != 1 || !strings.Contains(errs[0], "quota exceeded") {
		t.Fatalf("error events=%v body=%s", errs, body)
	}
}

func TestLibraryAISSEJSONFallback(t *testing.T) {
	var upstreamBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &upstreamBody)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		io.WriteString(w, `{"model":"json-model","choices":[{"message":{"content":"普通 JSON 回复"}}]}`)
	}))
	defer upstream.Close()
	w := aiSSERequest(t, upstream.URL, "", `{"model":"req-model","stream":true,"messages":[]}`, aiShared{Key: "k"})
	if up, _ := upstreamBody["stream"].(bool); !up {
		t.Fatalf("upstream stream=%v", upstreamBody["stream"])
	}
	if !strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("response should be SSE, got %q", w.Header().Get("Content-Type"))
	}
	done := eventDataByName(w.Body.String(), "done")
	if len(done) != 1 {
		t.Fatalf("done events=%v body=%s", done, w.Body.String())
	}
	var payload aiDonePayload
	if err := json.Unmarshal([]byte(done[0]), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Content != "普通 JSON 回复" || payload.Model != "json-model" {
		t.Fatalf("payload=%+v", payload)
	}
}

func TestLibraryAINonSSEClientKeepsJSONContract(t *testing.T) {
	rawReply := `{"choices":[{"message":{"content":"原有 JSON"}}]}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"stream":true`)) {
			t.Errorf("non-stream request forced stream:true: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, rawReply)
	}))
	defer upstream.Close()
	w := aiSSERequest(t, upstream.URL, "", `{"model":"m","stream":false,"messages":[]}`, aiShared{Key: "k"})
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type=%q", ct)
	}
	if w.Body.String() != rawReply {
		t.Fatalf("body=%q", w.Body.String())
	}
}

func TestLibraryAISSELocalValidationBeforeSSE(t *testing.T) {
	t.Setenv("BIOLOGY_AI_ENDPOINT", "http://127.0.0.1:1")
	r := httptest.NewRequest(http.MethodPost, "/library/ai", bytes.NewBufferString(`{"stream":true,"messages":[]}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Biology-AI-Endpoint", "http://127.0.0.1:1")
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set("X-Biology-Library", "1")
	w := httptest.NewRecorder()
	serveLibraryAI(w, r, aiShared{})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("validation failure wrote SSE headers: %q", w.Header().Get("Content-Type"))
	}
	if !strings.Contains(w.Body.String(), "缺少 API 密钥") {
		t.Fatalf("body=%q", w.Body.String())
	}
}

func TestAITimeoutsAligned(t *testing.T) {
	t.Setenv("BIOLOGY_AI_TIMEOUT", "")
	if got := aiTimeout(); got != 240*time.Second {
		t.Fatalf("default aiTimeout=%v", got)
	}
	if got := aiWriteTimeout(); got != 5*time.Minute {
		t.Fatalf("default aiWriteTimeout=%v", got)
	}
	t.Setenv("BIOLOGY_AI_TIMEOUT", "600")
	if got := aiWriteTimeout(); got < 600*time.Second+time.Minute {
		t.Fatalf("aiWriteTimeout for 600s=%v", got)
	}
}

func TestLibraryAISSETimeoutReportsError(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"超时前的片段\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer upstream.Close()
	t.Setenv("BIOLOGY_AI_ENDPOINT", upstream.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	r := httptest.NewRequest(http.MethodPost, "/library/ai", bytes.NewBufferString(`{"model":"m","stream":true,"messages":[]}`)).WithContext(ctx)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Biology-AI-Endpoint", upstream.URL)
	r.Header.Set("Accept", "text/event-stream")
	r.Header.Set("Authorization", "Bearer test-key")
	w := httptest.NewRecorder()
	serveLibraryAI(w, r, aiShared{Key: "k"})
	body := w.Body.String()
	if len(eventDataByName(body, "done")) != 0 {
		t.Fatalf("timed out stream reported as done: %s", body)
	}
	errs := eventDataByName(body, "error")
	if len(errs) != 1 {
		t.Fatalf("error events=%v body=%s", errs, body)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(errs[0]), &payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload["error"], "没有完成回复") {
		t.Fatalf("timeout error message=%q", payload["error"])
	}
}
