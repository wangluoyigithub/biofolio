package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// aiKeepaliveInterval is how often an SSE reply sends a comment line while the
// upstream model is still thinking or streaming. Tests shorten it.
var aiKeepaliveInterval = 15 * time.Second

// The administrator selects one destination. A browser cannot redirect a key
// or turn this route into a general-purpose proxy for the NAS network.
func serveLibraryAI(w http.ResponseWriter, r *http.Request, shared aiShared) {
	endpoint := os.Getenv("BIOLOGY_AI_ENDPOINT")
	if endpoint == "" || r.Header.Get("X-Biology-AI-Endpoint") != endpoint {
		http.Error(w, "AI 地址与服务端配置不符", http.StatusBadRequest)
		return
	}
	token := r.Header.Get("Authorization")
	if !strings.HasPrefix(token, "Bearer ") || strings.TrimSpace(strings.TrimPrefix(token, "Bearer ")) == "" {
		// A teacher without a key of their own uses the administrator's.
		if shared.Key == "" {
			http.Error(w, "缺少 API 密钥：请管理员在「设置 → AI」保存共用密钥，或自己填写密钥", http.StatusBadRequest)
			return
		}
		token = "Bearer " + shared.Key
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
	if err != nil {
		http.Error(w, "请求过大或读取失败", http.StatusRequestEntityTooLarge)
		return
	}
	// Streaming is opt-in: Accept: text/event-stream or a body with
	// "stream": true. Everything else keeps the original JSON contract.
	wantsStream := strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream")
	reqModel := ""
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) == nil {
		var streamFlag bool
		if raw, ok := fields["stream"]; ok && json.Unmarshal(raw, &streamFlag) == nil && streamFlag {
			wantsStream = true
		}
		if raw, ok := fields["model"]; ok {
			json.Unmarshal(raw, &reqModel)
		}
	}
	if wantsStream {
		if fields == nil {
			fields = map[string]json.RawMessage{}
		}
		fields["stream"] = json.RawMessage("true")
		if updated, err := json.Marshal(fields); err == nil {
			body = updated
		}
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		http.Error(w, "AI 服务地址无效", http.StatusBadGateway)
		return
	}
	req.Header.Set("Authorization", token)
	req.Header.Set("Content-Type", "application/json")
	if wantsStream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if wantsStream {
		serveLibraryAIStream(w, r, req, reqModel)
		return
	}
	client := http.Client{Timeout: aiTimeout(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		if aiIsTimeout(err) {
			http.Error(w, "AI 服务在 "+aiTimeout().String()+" 内没有回复，可在服务端用 BIOLOGY_AI_TIMEOUT 调长", http.StatusGatewayTimeout)
			return
		}
		http.Error(w, "无法连接 AI 服务", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		// Pass on the start of the provider's explanation (wrong key, model
		// name, quota…), as plain text.
		http.Error(w, aiUpstreamStatusMessage(response), response.StatusCode)
		return
	}
	const limit = 16 << 20
	reply, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		http.Error(w, "读取 AI 回复失败", http.StatusBadGateway)
		return
	}
	if len(reply) > limit {
		http.Error(w, "AI 回复超过 16MB，已放弃以免保存不完整的结果", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(reply)
}

func aiIsTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if e, ok := err.(interface{ Timeout() bool }); ok && e.Timeout() {
		return true
	}
	return false
}

func aiCleanDetail(raw []byte, limit int) string {
	if len(raw) > limit {
		raw = raw[:limit]
	}
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' && r != '\n' {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(string(raw), "")))
}

func aiUpstreamStatusMessage(response *http.Response) string {
	detail, _ := io.ReadAll(io.LimitReader(response.Body, 600))
	message := "AI 服务返回 " + response.Status
	if text := aiCleanDetail(detail, 600); text != "" {
		message += "：" + text
	}
	return message
}

// aiSSEWriter serializes SSE writes with the keepalive goroutine.
type aiSSEWriter struct {
	mu   sync.Mutex
	w    http.ResponseWriter
	rc   *http.ResponseController
	dead bool
}

func (s *aiSSEWriter) write(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead {
		return nil
	}
	if _, err := io.WriteString(s.w, text); err != nil {
		return err
	}
	return s.rc.Flush()
}

func (s *aiSSEWriter) event(name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.write("event: " + name + "\ndata: " + string(data) + "\n\n")
}

func (s *aiSSEWriter) errorEvent(message string) {
	_ = s.event("error", map[string]string{"error": message})
}

// startKeepalive flushes a comment line every interval until stop is called.
func (s *aiSSEWriter) startKeepalive(interval time.Duration) func() {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				_ = s.write(": keepalive\n\n")
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			wg.Wait()
		})
	}
}

type aiDonePayload struct {
	Content string `json:"content"`
	Model   string `json:"model"`
}

type aiStreamChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
		} `json:"delta"`
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error json.RawMessage `json:"error"`
}

func aiErrorDetail(raw json.RawMessage, source string) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var obj struct {
		Message string `json:"message"`
		Error   string `json:"error"`
		Detail  string `json:"detail"`
		Type    string `json:"type"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		for _, candidate := range []string{obj.Message, obj.Error, obj.Detail, obj.Type} {
			if candidate = strings.TrimSpace(candidate); candidate != "" {
				return candidate
			}
		}
	}
	return aiCleanDetail(raw, 600)
}

func serveLibraryAIStream(w http.ResponseWriter, r *http.Request, req *http.Request, reqModel string) {
	rc := http.NewResponseController(w)
	// Long reasoning/streaming replies outlive http.Server.WriteTimeout; the
	// upstream client timeout and the client's own abort bound the request.
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	writer := &aiSSEWriter{w: w, rc: rc}
	if writer.write(": connected\n\n") != nil {
		return
	}
	stopKeepalive := writer.startKeepalive(aiKeepaliveInterval)
	defer stopKeepalive()

	client := http.Client{Timeout: aiTimeout(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		if aiIsTimeout(err) {
			writer.errorEvent("AI 服务在 " + aiTimeout().String() + " 内没有回复，可在服务端用 BIOLOGY_AI_TIMEOUT 调长")
		} else if r.Context().Err() != nil {
			writer.errorEvent("请求已取消或超时，AI 服务未返回结果")
		} else {
			writer.errorEvent("无法连接 AI 服务")
		}
		return
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		writer.errorEvent(aiUpstreamStatusMessage(response))
		return
	}

	contentType := strings.ToLower(response.Header.Get("Content-Type"))
	if !strings.Contains(contentType, "text/event-stream") {
		// Upstream ignored stream:true and answered with a normal JSON body.
		const limit = 16 << 20
		reply, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
		if err != nil {
			if aiIsTimeout(err) || r.Context().Err() != nil {
				writer.errorEvent("AI 服务在 " + aiTimeout().String() + " 内没有完成回复，可在服务端用 BIOLOGY_AI_TIMEOUT 调长")
			} else {
				writer.errorEvent("读取 AI 回复失败")
			}
			return
		}
		if len(reply) > limit {
			writer.errorEvent("AI 回复超过 16MB，已放弃以免保存不完整的结果")
			return
		}
		var parsed aiStreamChunk
		if json.Unmarshal(reply, &parsed) != nil {
			writer.errorEvent("AI 服务返回了无法解析的内容")
			return
		}
		if len(bytes.TrimSpace(parsed.Error)) > 0 && string(bytes.TrimSpace(parsed.Error)) != "null" {
			detail := aiErrorDetail(parsed.Error, "json")
			if detail == "" {
				detail = "未知错误"
			}
			writer.errorEvent("AI 服务返回错误：" + detail)
			return
		}
		content := ""
		if len(parsed.Choices) > 0 {
			content = parsed.Choices[0].Message.Content
		}
		if strings.TrimSpace(content) == "" {
			writer.errorEvent("AI 服务未返回有效内容，请检查模型是否兼容")
			return
		}
		model := parsed.Model
		if model == "" {
			model = reqModel
		}
		_ = writer.event("done", aiDonePayload{Content: content, Model: model})
		return
	}

	// Parse the upstream OpenAI-compatible SSE stream line by line. ReadBytes
	// has no line-length cap, so very large chunks are not truncated.
	reader := bufio.NewReaderSize(response.Body, 64*1024)
	const limit = 16 << 20
	var content strings.Builder
	model := ""
	pending := ""
	gotDone := false
	var readErr error
	var errMessage string
	var lastReasoning time.Time

	handlePayload := func(payload string) bool {
		payload = strings.TrimSpace(payload)
		if payload == "" {
			return false
		}
		if payload == "[DONE]" {
			gotDone = true
			return true
		}
		var chunk aiStreamChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			errMessage = "AI 服务返回了无法解析的流式数据"
			return true
		}
		if chunk.Model != "" {
			model = chunk.Model
		}
		if len(bytes.TrimSpace(chunk.Error)) > 0 && string(bytes.TrimSpace(chunk.Error)) != "null" {
			detail := aiErrorDetail(chunk.Error, "stream")
			if detail == "" {
				detail = "未知错误"
			}
			errMessage = "AI 服务返回错误：" + detail
			return true
		}
		if len(chunk.Choices) == 0 {
			return false
		}
		delta := chunk.Choices[0].Delta
		if delta.ReasoningContent != "" || delta.Reasoning != "" {
			if time.Since(lastReasoning) >= aiKeepaliveInterval {
				_ = writer.write(": reasoning\n\n")
				lastReasoning = time.Now()
			}
		}
		if delta.Content != "" {
			if content.Len()+len(delta.Content) > limit {
				errMessage = "AI 回复超过 16MB，已放弃以免保存不完整的结果"
				return true
			}
			content.WriteString(delta.Content)
			_ = writer.event("delta", map[string]string{"delta": delta.Content})
		}
		// Some gateways put a complete message in a single chunk.
		if delta.Content == "" && len(chunk.Choices[0].Message.Content) > 0 {
			if content.Len()+len(chunk.Choices[0].Message.Content) > limit {
				errMessage = "AI 回复超过 16MB，已放弃以免保存不完整的结果"
				return true
			}
			content.WriteString(chunk.Choices[0].Message.Content)
		}
		return false
	}

readLoop:
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			text := strings.TrimSuffix(string(line), "\n")
			text = strings.TrimSuffix(text, "\r")
			if text == "" {
				if pending != "" {
					handlePayload(pending)
					pending = ""
					if gotDone || errMessage != "" {
						break readLoop
					}
				}
			} else if strings.HasPrefix(text, "data:") {
				value := strings.TrimPrefix(text, "data:")
				value = strings.TrimPrefix(value, " ")
				if pending == "" {
					pending = value
				} else {
					pending += "\n" + value
				}
				if pending == "[DONE]" || json.Valid([]byte(pending)) {
					if handlePayload(pending) {
						pending = ""
						if gotDone || errMessage != "" {
							break readLoop
						}
					} else {
						pending = ""
					}
				}
			}
			// Comments (":"), "event:" lines and other SSE fields are ignored;
			// data JSON carries every upstream event we need.
		}
		if err != nil {
			if err == io.EOF {
				if pending != "" {
					handlePayload(pending)
					pending = ""
				}
				if errMessage == "" && r.Context().Err() != nil {
					readErr = r.Context().Err()
				}
			} else {
				readErr = err
			}
			break
		}
	}

	stopKeepalive()
	if errMessage != "" {
		writer.errorEvent(errMessage)
		return
	}
	if readErr != nil || r.Context().Err() != nil {
		if aiIsTimeout(readErr) || errors.Is(r.Context().Err(), context.DeadlineExceeded) {
			writer.errorEvent("AI 服务在 " + aiTimeout().String() + " 内没有完成回复，可在服务端用 BIOLOGY_AI_TIMEOUT 调长")
		} else {
			writer.errorEvent("AI 流式回复中断，未收到完整结果，请重试")
		}
		return
	}
	if !gotDone && content.Len() == 0 {
		writer.errorEvent("AI 流式回复中断，未收到有效内容，请重试")
		return
	}
	finalContent := content.String()
	if strings.TrimSpace(finalContent) == "" {
		writer.errorEvent("AI 服务未返回有效内容，请检查模型是否兼容")
		return
	}
	if model == "" {
		model = reqModel
	}
	_ = writer.event("done", aiDonePayload{Content: finalContent, Model: model})
}

// aiTimeout is how long one AI request may take: BIOLOGY_AI_TIMEOUT seconds,
// 240 by default, between 10 and 600.
func aiTimeout() time.Duration {
	n, err := strconv.Atoi(os.Getenv("BIOLOGY_AI_TIMEOUT"))
	if err != nil || n < 10 || n > 600 {
		n = 240
	}
	return time.Duration(n) * time.Second
}

// aiWriteTimeout keeps the HTTP server's write deadline comfortably past the
// longest allowed AI request so long streams are not cut mid-reply.
func aiWriteTimeout() time.Duration {
	t := aiTimeout() + time.Minute
	if t < 5*time.Minute {
		t = 5 * time.Minute
	}
	return t
}
