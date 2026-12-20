// biofolio-mcp is a small stdio MCP bridge.  It talks to the authenticated
// Biofolio business API; it never opens the SQLite database and never exposes
// a general SQL or shell tool.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type bridge struct {
	base   string
	cookie string
	client *http.Client
}

func main() {
	b, err := newBridge()
	if err != nil {
		fmt.Fprintln(os.Stderr, "biofolio-mcp:", err)
		os.Exit(1)
	}
	if err := b.loop(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "biofolio-mcp:", err)
		os.Exit(1)
	}
}

func newBridge() (*bridge, error) {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("BIOFOLIO_URL")), "/")
	if base == "" {
		base = "http://127.0.0.1:18765/biology"
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return nil, errors.New("BIOFOLIO_URL 只允许本机 HTTP 地址")
	}
	host := u.Hostname()
	if host != "localhost" && net.ParseIP(host) != nil && !net.ParseIP(host).IsLoopback() && !net.ParseIP(host).IsPrivate() {
		return nil, errors.New("为避免把 MCP 暴露到公网，BIOFOLIO_URL 必须是本机或内网地址")
	}
	if host != "localhost" && net.ParseIP(host) == nil {
		return nil, errors.New("BIOFOLIO_URL 主机名必须是 localhost 或显式内网 IP")
	}
	return &bridge{base: base, cookie: os.Getenv("BIOFOLIO_SESSION"), client: &http.Client{Timeout: 45 * time.Second}}, nil
}

func (b *bridge) loop(in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	enc := json.NewEncoder(out)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			if err := enc.Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "JSON 格式无效"}}); err != nil {
				return err
			}
			continue
		}
		resp := b.handle(req)
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (b *bridge) handle(req rpcRequest) rpcResponse {
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	result, code, err := b.call(req.Method, req.Params)
	if err != nil {
		resp.Error = &rpcError{Code: code, Message: err.Error()}
		return resp
	}
	resp.Result = result
	return resp
}

func (b *bridge) call(method string, params json.RawMessage) (any, int, error) {
	switch method {
	case "initialize":
		return map[string]any{"protocolVersion": "2025-03-26", "capabilities": map[string]any{"resources": map[string]any{"subscribe": false}, "tools": map[string]any{}, "prompts": map[string]any{}}, "serverInfo": map[string]string{"name": "biofolio-mcp", "version": "0.1.0"}}, 0, nil
	case "notifications/initialized", "ping":
		return map[string]any{}, 0, nil
	case "resources/list":
		return map[string]any{"resources": []any{
			map[string]any{"uri": "biofolio://exams", "name": "试卷列表", "description": "当前账号可见的试卷和题目数量"},
			map[string]any{"uriTemplate": "biofolio://exam/{paper_id}", "name": "试卷详情"},
			map[string]any{"uriTemplate": "biofolio://question/{question_id}", "name": "题目详情"},
			map[string]any{"uriTemplate": "biofolio://rubric/{question_id}", "name": "评分细则"},
			map[string]any{"uriTemplate": "biofolio://rubric/{question_id}/history", "name": "评分细则历史"},
			map[string]any{"uriTemplate": "biofolio://question/{question_id}/impact", "name": "题目影响范围"},
			map[string]any{"uri": "biofolio://release/status", "name": "发布前状态"},
			map[string]any{"uri": "biofolio://reports/daily", "name": "今日工作摘要"},
		}}, 0, nil
	case "tools/list":
		return map[string]any{"tools": toolCatalog()}, 0, nil
	case "prompts/list":
		return map[string]any{"prompts": promptCatalog()}, 0, nil
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		if json.Unmarshal(params, &p) != nil || p.URI == "" {
			return nil, -32602, errors.New("缺少资源地址")
		}
		return b.readResource(p.URI)
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(params, &p) != nil || p.Name == "" {
			return nil, -32602, errors.New("缺少工具名称")
		}
		return b.callTool(p.Name, p.Arguments)
	case "prompts/get":
		var p struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(params, &p) != nil {
			return nil, -32602, errors.New("提示模板参数无效")
		}
		for _, item := range promptCatalog() {
			if item["name"] == p.Name {
				return map[string]any{"description": item["description"], "messages": []any{map[string]any{"role": "user", "content": map[string]any{"type": "text", "text": item["template"]}}}}, 0, nil
			}
		}
		return nil, -32602, errors.New("没有这个提示模板")
	default:
		return nil, -32601, errors.New("MCP 方法暂不支持")
	}
}

func toolSchema(properties map[string]any, required []string) map[string]any {
	return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
}

func toolCatalog() []map[string]any {
	target := map[string]any{"type": "string", "description": "题目或试卷编号"}
	return []map[string]any{
		{"name": "list_exams", "description": "列出当前账号可见的试卷", "inputSchema": toolSchema(map[string]any{}, nil)},
		{"name": "get_exam", "description": "读取一份试卷及题目摘要", "inputSchema": toolSchema(map[string]any{"target": target}, []string{"target"})},
		{"name": "get_question", "description": "读取一道题，自动去除学生身份和敏感字段", "inputSchema": toolSchema(map[string]any{"target": target}, []string{"target"})},
		{"name": "get_rubric", "description": "读取评分细则相关资料", "inputSchema": toolSchema(map[string]any{"target": target}, []string{"target"})},
		{"name": "get_rubric_history", "description": "读取评分细则草稿历史", "inputSchema": toolSchema(map[string]any{"target": target}, []string{"target"})},
		{"name": "get_question_impact", "description": "查看题目或试卷的批改包影响范围", "inputSchema": toolSchema(map[string]any{"target": target}, []string{"target"})},
		{"name": "get_run_status", "description": "读取任务状态；没有统一任务表时会明确说明", "inputSchema": toolSchema(map[string]any{}, nil)},
		{"name": "list_failed_runs", "description": "读取失败任务摘要", "inputSchema": toolSchema(map[string]any{}, nil)},
		{"name": "get_release_status", "description": "读取发布前状态", "inputSchema": toolSchema(map[string]any{}, nil)},
		{"name": "analyze_question", "description": "分析题面资料是否完整", "inputSchema": toolSchema(map[string]any{"target": target}, []string{"target"})},
		{"name": "validate_rubric", "description": "检查评分细则资料", "inputSchema": toolSchema(map[string]any{"target": target}, []string{"target"})},
		{"name": "check_exam_consistency", "description": "检查整卷题目资料完整性", "inputSchema": toolSchema(map[string]any{"target": target}, []string{"target"})},
		{"name": "compare_rubric_versions", "description": "比较评分细则版本；没有历史时明确说明", "inputSchema": toolSchema(map[string]any{"target": target}, []string{"target"})},
		{"name": "diagnose_failed_run", "description": "诊断失败任务；仅使用已有错误摘要", "inputSchema": toolSchema(map[string]any{"target": target}, []string{"target"})},
		{"name": "check_release_readiness", "description": "生成发布前只读检查", "inputSchema": toolSchema(map[string]any{}, nil)},
		{"name": "generate_daily_report", "description": "生成今日教师工作摘要", "inputSchema": toolSchema(map[string]any{}, nil)},
		{"name": "draft_rubric_revision", "description": "生成待教师确认的评分细则修改草案，不直接写入", "inputSchema": toolSchema(map[string]any{"target": target, "instruction": map[string]any{"type": "string"}}, []string{"target", "instruction"})},
		{"name": "draft_batch_rubric_revision", "description": "批量草案入口；当前只允许逐项草拟，避免误改整卷", "inputSchema": toolSchema(map[string]any{"target": target, "instruction": map[string]any{"type": "string"}}, []string{"target", "instruction"})},
		{"name": "draft_consistency_fix", "description": "生成一致性修复草案，不直接写入", "inputSchema": toolSchema(map[string]any{"target": target, "instruction": map[string]any{"type": "string"}}, []string{"target", "instruction"})},
		{"name": "draft_release_plan", "description": "生成发布计划草案", "inputSchema": toolSchema(map[string]any{"instruction": map[string]any{"type": "string"}}, []string{"instruction"})},
		{"name": "draft_rollback_plan", "description": "生成回滚计划草案", "inputSchema": toolSchema(map[string]any{"instruction": map[string]any{"type": "string"}}, []string{"instruction"})},
		{"name": "apply_rubric_revision", "description": "确认并记录交给 BIO-022 页面处理；不会绕过保护直接改库", "inputSchema": toolSchema(map[string]any{"draftId": map[string]any{"type": "string"}, "confirmed": map[string]any{"type": "boolean"}, "idempotencyKey": map[string]any{"type": "string"}, "expectedHash": map[string]any{"type": "string"}, "reason": map[string]any{"type": "string"}}, []string{"draftId", "confirmed", "idempotencyKey", "expectedHash", "reason"})},
		{"name": "apply_batch_rubric_revision", "description": "批量写入暂不开放，避免绕过逐项确认", "inputSchema": toolSchema(map[string]any{}, nil)},
		{"name": "rerun_synthetic_grading", "description": "重新执行合成批改（当前仅页面人工触发）", "inputSchema": toolSchema(map[string]any{}, nil)},
		{"name": "create_release_candidate", "description": "创建发布候选（当前只读）", "inputSchema": toolSchema(map[string]any{}, nil)},
		{"name": "rollback_revision", "description": "回滚评分细则（当前必须在页面人工确认）", "inputSchema": toolSchema(map[string]any{}, nil)},
	}
}

func promptCatalog() []map[string]any {
	return []map[string]any{
		{"name": "review-rubric", "description": "检查一题或一套卷子的评分细则", "template": "请检查目标题目或试卷的评分细则，优先指出会影响得分的错误，并说明依据。"},
		{"name": "diagnose-question", "description": "诊断指定题目的资料或任务问题", "template": "请诊断这道题最近的资料和失败原因，只依据系统已有记录，不要猜测。"},
		{"name": "check-exam-before-release", "description": "执行发布前检查", "template": "请执行发布前只读检查，列出阻断项、风险和需要教师确认的内容。"},
		{"name": "prepare-release-report", "description": "生成发布说明和回滚点", "template": "请根据当前发布状态生成发布说明、风险、回滚点和上线验收清单。"},
		{"name": "summarize-failed-runs", "description": "汇总失败任务", "template": "请按题目、题型和错误类型汇总失败任务；没有统一失败记录时请明确说明。"},
		{"name": "daily-teacher-work", "description": "生成教师今天的工作摘要", "template": "请按优先级列出今天最需要教师处理的题目、评分细则和发布事项。"},
	}
}

func (b *bridge) readResource(uri string) (any, int, error) {
	if uri == "biofolio://exams" {
		return b.post("/library/agent/read", map[string]any{"kind": "list_exams"})
	}
	if uri == "biofolio://reports/daily" {
		return b.post("/library/agent/read", map[string]any{"kind": "generate_daily_report"})
	}
	const prefix = "biofolio://"
	if !strings.HasPrefix(uri, prefix) {
		return nil, -32602, errors.New("资源地址无效")
	}
	path := strings.TrimPrefix(uri, prefix)
	parts := strings.Split(path, "/")
	if len(parts) == 3 && parts[0] == "rubric" && parts[2] == "history" {
		return b.post("/library/agent/read", map[string]any{"kind": "get_rubric_history", "target": parts[1]})
	}
	if len(parts) == 3 && parts[0] == "question" && parts[2] == "impact" {
		return b.post("/library/agent/read", map[string]any{"kind": "get_question_impact", "target": parts[1]})
	}
	if len(parts) != 2 {
		if path == "release/status" {
			return b.post("/library/agent/read", map[string]any{"kind": "get_release_status"})
		}
		return nil, -32602, errors.New("资源地址缺少编号")
	}
	kind := map[string]string{"exam": "get_exam", "question": "get_question", "rubric": "get_rubric"}[parts[0]]
	if kind == "" {
		return nil, -32602, errors.New("资源类型不支持")
	}
	return b.post("/library/agent/read", map[string]any{"kind": kind, "target": parts[1]})
}

func (b *bridge) callTool(name string, args json.RawMessage) (any, int, error) {
	var input map[string]any
	if len(args) != 0 && json.Unmarshal(args, &input) != nil {
		return nil, -32602, errors.New("工具参数格式无效")
	}
	if input == nil {
		input = map[string]any{}
	}
	if name == "draft_rubric_revision" {
		input["kind"] = "question"
		return b.post("/library/agent/draft", input)
	}
	if name == "apply_rubric_revision" {
		return b.post("/library/agent/apply", input)
	}
	if strings.HasPrefix(name, "draft_") || strings.HasPrefix(name, "apply_") || name == "rerun_synthetic_grading" || name == "create_release_candidate" || name == "rollback_revision" {
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": "当前版本为安全起步版：该操作暂不自动执行，请回到 Biofolio 页面，在确认和现有保护流程下完成。"}}}, 0, nil
	}
	readKinds := map[string]string{
		"list_exams": "list_exams", "get_exam": "get_exam", "get_question": "get_question", "get_rubric": "get_rubric", "get_rubric_history": "get_rubric_history", "compare_rubric_versions": "get_rubric_history",
		"get_question_impact": "get_question_impact", "get_run_status": "get_run_status", "list_failed_runs": "list_failed_runs",
		"get_release_status": "get_release_status", "generate_daily_report": "generate_daily_report", "check_release_readiness": "check_release_readiness",
		"analyze_question": "analyze_question", "validate_rubric": "get_rubric", "diagnose_failed_run": "get_run_status", "check_exam_consistency": "get_exam",
	}
	if kind := readKinds[name]; kind != "" {
		input["kind"] = kind
		if strings.HasPrefix(name, "analyze_") || strings.HasPrefix(name, "validate_") || strings.HasPrefix(name, "check_") {
			return b.post("/library/agent/analyze", input)
		}
		return b.post("/library/agent/read", input)
	}
	return nil, -32602, errors.New("工具暂不支持")
}

func (b *bridge) post(path string, body map[string]any) (any, int, error) {
	data, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+path, bytes.NewReader(data))
	if err != nil {
		return nil, -32000, errors.New("无法建立 Biofolio 请求")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Biology-Library", "1")
	if b.cookie != "" {
		req.Header.Set("Cookie", "biology_session="+b.cookie)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, -32000, errors.New("无法连接 Biofolio，请确认服务已启动")
	}
	defer resp.Body.Close()
	var value any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&value); err != nil {
		return nil, -32000, errors.New("Biofolio 返回格式无效")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := "Biofolio 请求失败"
		if obj, ok := value.(map[string]any); ok {
			if text, ok := obj["error"].(string); ok && text != "" {
				message = text
			}
		}
		return nil, -32000, errors.New(message)
	}
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": mustJSON(value)}}}, 0, nil
}

func mustJSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(b)
}
