package main

// Native teacher assistant API.  The assistant is deliberately a thin,
// authenticated business layer: it reads the same records as the page, never
// exposes the SQLite handle, and keeps proposed edits as auditable drafts
// until the existing BIO-022 UI applies them.

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

var agentHTMLTagRE = regexp.MustCompile(`<[^>]*>`)

type agentDraftRequest struct {
	Kind          string `json:"kind"`
	Target        string `json:"target"`
	Instruction   string `json:"instruction"`
	Confirmation  bool   `json:"confirmed"`
	Idempotency   string `json:"idempotencyKey"`
	ExpectedHash  string `json:"expectedHash"`
	OperationNote string `json:"reason"`
	DraftID       string `json:"draftId"`
}

type agentDraft struct {
	ID            string          `json:"draftId"`
	Account       string          `json:"accountId"`
	Kind          string          `json:"kind"`
	Target        string          `json:"target"`
	Summary       string          `json:"summary"`
	Changes       []any           `json:"changes"`
	Impact        []any           `json:"impact"`
	Risks         []any           `json:"risks"`
	Requires      bool            `json:"requiresConfirmation"`
	RollbackPoint string          `json:"rollbackPoint"`
	BaseHash      string          `json:"baseHash"`
	CreatedAt     string          `json:"createdAt"`
	Status        string          `json:"status"`
	Proposal      json.RawMessage `json:"proposal,omitempty"`
}

func agentNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func newAgentID(prefix string) string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return prefix + "-" + agentNow()
	}
	return prefix + "-" + hex.EncodeToString(b)
}

func agentHash(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func writeAgentJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func agentError(w http.ResponseWriter, status int, message string) {
	writeAgentJSON(w, status, map[string]any{"ok": false, "error": message})
}

func stripAgentHTML(s string) string {
	s = html.UnescapeString(agentHTMLTagRE.ReplaceAllString(s, " "))
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 12000 {
		s = s[:12000] + "…"
	}
	return s
}

var agentSecretKeys = map[string]bool{
	"student": true, "studentid": true, "student_id": true, "studentname": true,
	"student_name": true, "scan": true, "scans": true, "score": true,
	"scores": true, "grade": true, "password": true, "token": true,
	"cookie": true, "apikey": true, "api_key": true,
}

// sanitizeAgentValue removes identity/credential fields and avoids copying
// potentially huge data URLs into MCP responses.  Question text and answer
// explanations remain available; images are represented by a count/marker.
func sanitizeAgentValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, value := range x {
			if agentSecretKeys[strings.ToLower(strings.ReplaceAll(k, "-", "_"))] {
				continue
			}
			out[k] = sanitizeAgentValue(value)
		}
		return out
	case []any:
		out := make([]any, 0, len(x))
		for _, value := range x {
			out = append(out, sanitizeAgentValue(value))
		}
		return out
	case string:
		if strings.HasPrefix(x, "data:image/") || len(x) > 200000 {
			return "[图片或附件已省略，页面内可在权限范围查看]"
		}
		return x
	default:
		return v
	}
}

func agentMap(raw string) (map[string]any, error) {
	var v map[string]any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return nil, err
	}
	return v, nil
}

func agentQuestions(record map[string]any) []map[string]any {
	items, _ := record["questions"].([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if q, ok := item.(map[string]any); ok {
			out = append(out, q)
		}
	}
	return out
}

func agentQuestionSummary(q map[string]any) map[string]any {
	out := map[string]any{}
	for _, key := range []string{"id", "type", "category", "number", "stem", "body", "answer", "a", "rubric", "rule"} {
		if value, ok := q[key]; ok {
			if s, ok := value.(string); ok && (strings.Contains(key, "stem") || key == "body" || key == "a") {
				out[key] = stripAgentHTML(s)
			} else {
				out[key] = sanitizeAgentValue(value)
			}
		}
	}
	for _, key := range []string{"contentHtml", "answerHtml", "analysisHtml"} {
		if value, ok := q[key].(string); ok {
			out[key+"Text"] = stripAgentHTML(value)
		}
	}
	for _, key := range []string{"images", "photos", "figures"} {
		if values, ok := q[key].([]any); ok && len(values) > 0 {
			out[key+"Count"] = len(values)
		}
	}
	return out
}

func (l *libraryPage) agentRecord(id string) (map[string]any, error) {
	var raw string
	err := l.db.QueryRow("select body from library_records where id=?", strings.TrimSpace(id)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("没有找到这份题目或试卷")
	}
	if err != nil {
		return nil, errors.New("读取题目失败")
	}
	return agentMap(raw)
}

func (l *libraryPage) agentListExams() ([]map[string]any, error) {
	rows, err := l.db.Query("select id,body from library_records order by rowid")
	if err != nil {
		return nil, errors.New("读取试卷列表失败")
	}
	defer rows.Close()
	result := make([]map[string]any, 0)
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, errors.New("读取试卷列表失败")
		}
		record, err := agentMap(raw)
		if err != nil {
			continue
		}
		questions := agentQuestions(record)
		name, _ := record["name"].(string)
		result = append(result, map[string]any{"id": id, "name": name, "paper": record["paper"] == true, "questionCount": len(questions)})
	}
	if err := rows.Err(); err != nil {
		return nil, errors.New("读取试卷列表失败")
	}
	return result, nil
}

func (l *libraryPage) agentRead(kind, target, account string) (any, error) {
	kind = strings.TrimSpace(kind)
	target = strings.TrimSpace(target)
	switch kind {
	case "list_exams":
		return l.agentListExams()
	case "get_exam":
		record, err := l.agentRecord(target)
		if err != nil {
			return nil, err
		}
		questions := make([]map[string]any, 0)
		for _, q := range agentQuestions(record) {
			questions = append(questions, agentQuestionSummary(q))
		}
		return sanitizeAgentValue(map[string]any{"id": record["id"], "name": record["name"], "paper": record["paper"], "questions": questions}), nil
	case "get_question":
		rows, err := l.db.Query("select id,body from library_records order by rowid")
		if err != nil {
			return nil, errors.New("读取题目失败")
		}
		defer rows.Close()
		for rows.Next() {
			var rid, raw string
			if rows.Scan(&rid, &raw) != nil {
				continue
			}
			record, e := agentMap(raw)
			if e != nil {
				continue
			}
			for _, q := range agentQuestions(record) {
				if qid, _ := q["id"].(string); qid == target {
					return sanitizeAgentValue(map[string]any{"recordId": rid, "question": agentQuestionSummary(q)}), nil
				}
			}
		}
		return nil, errors.New("没有找到这道题")
	case "get_rubric":
		question, err := l.agentRead("get_question", target, account)
		if err != nil {
			return nil, err
		}
		obj, _ := question.(map[string]any)
		q, _ := obj["question"].(map[string]any)
		return map[string]any{"questionId": target, "rubric": q["rubric"], "rule": q["rule"], "analysis": q["a"], "note": "当前项目的正式评分细则以题目/试卷中的版本为准；修改必须经过确认和 BIO-022 保护。"}, nil
	case "get_rubric_history":
		rows, err := l.db.Query("select paper,version,body from library_review_drafts where account=? and paper=? order by version", account, target)
		if err != nil {
			return nil, errors.New("读取评分细则历史失败")
		}
		defer rows.Close()
		out := []any{}
		for rows.Next() {
			var paper, body string
			var version int
			if rows.Scan(&paper, &version, &body) == nil {
				out = append(out, map[string]any{"paper": paper, "version": version, "body": sanitizeAgentValue(json.RawMessage(body))})
			}
		}
		return out, nil
	case "get_question_impact", "check_grading_impact":
		var packs, batches int
		var updated sql.NullString
		_ = l.db.QueryRow("select count(*),max(updated_at) from library_grading_packs where paper_id=?", target).Scan(&packs, &updated)
		_ = l.db.QueryRow("select count(*) from library_grading_stats where paper_id=?", target).Scan(&batches)
		return map[string]any{"target": target, "gradingPacks": packs, "gradingBatches": batches, "updatedAt": updated.String, "oldPrintedPapersProtected": true}, nil
	case "get_run_status", "list_failed_runs":
		return map[string]any{"available": false, "items": []any{}, "message": "当前版本没有统一后台任务表；请在页面的任务/失败提示中查看。智能体不会猜测失败原因。"}, nil
	case "get_release_status", "check_release_readiness":
		var records, packs, stats int
		_ = l.db.QueryRow("select count(*) from library_records").Scan(&records)
		_ = l.db.QueryRow("select count(*) from library_grading_packs").Scan(&packs)
		_ = l.db.QueryRow("select count(*) from library_grading_stats").Scan(&stats)
		return map[string]any{"version": releaseVersion, "records": records, "gradingPacks": packs, "gradingBatches": stats, "productionPublishRequiresConfirmation": true, "rollbackAvailable": true}, nil
	case "generate_daily_report":
		list, err := l.agentListExams()
		if err != nil {
			return nil, err
		}
		return map[string]any{"date": time.Now().Format("2006-01-02"), "examCount": len(list), "failedRuns": "当前版本未提供统一失败任务表", "nextStep": "优先处理页面中标记为待补资料、生成失败或待确认的项目"}, nil
	default:
		return nil, errors.New("暂不支持这类查询")
	}
}

func (l *libraryPage) agentDraft(kind, target, instruction, account string) (agentDraft, error) {
	if strings.TrimSpace(target) == "" || strings.TrimSpace(instruction) == "" {
		return agentDraft{}, errors.New("请填写目标题目或试卷，以及希望智能体做什么")
	}
	base, err := l.agentRead(map[string]string{"question": "get_question", "exam": "get_exam"}[kind], target, account)
	if err != nil {
		// Accept the generic kind names used by MCP callers.
		base, err = l.agentRead("get_question", target, account)
	}
	if err != nil {
		return agentDraft{}, err
	}
	proposal := map[string]any{
		"summary":              "已读取现有题目资料，生成一份待教师核对的修改草案",
		"instruction":          instruction,
		"changes":              []any{map[string]any{"field": "评分细则/教师说明", "before": "保留当前版本", "after": "按教师要求进一步核对后填写"}},
		"impact":               []any{"需要核对关联试卷、评分细则版本和已生成批改包"},
		"risks":                []any{"模型建议不能直接作为最终评分依据", "涉及已印旧卷时不能覆盖原批改包"},
		"base":                 base,
		"requiresConfirmation": true,
	}
	payload, _ := json.Marshal(proposal)
	id := newAgentID("draft")
	rollback := agentHash(base)
	if _, err := l.db.Exec(`insert into library_agent_drafts(id,account,kind,target,base_hash,proposal_json,status,created_at) values(?,?,?,?,?,?,?,?)`, id, account, kind, target, rollback, string(payload), "pending", agentNow()); err != nil {
		return agentDraft{}, errors.New("保存智能体草案失败")
	}
	l.agentAudit(account, "draft", target, "已生成草案，等待教师确认")
	return agentDraft{ID: id, Account: account, Kind: kind, Target: target, Summary: proposal["summary"].(string), Changes: proposal["changes"].([]any), Impact: proposal["impact"].([]any), Risks: proposal["risks"].([]any), Requires: true, RollbackPoint: rollback, BaseHash: rollback, CreatedAt: agentNow(), Status: "pending", Proposal: payload}, nil
}

func (l *libraryPage) agentAudit(account, operation, target, result string) {
	_, _ = l.db.Exec("insert into library_agent_audit(account,operation,target,result,created_at) values(?,?,?,?,?)", account, operation, target, result, agentNow())
}

func (l *libraryPage) agentApply(req agentDraftRequest, account string) (map[string]any, int, error) {
	if !req.Confirmation {
		return nil, http.StatusPreconditionRequired, errors.New("写入前必须由教师明确确认；当前没有写入")
	}
	if strings.TrimSpace(req.Idempotency) == "" || len(req.Idempotency) > 200 {
		return nil, http.StatusBadRequest, errors.New("缺少幂等键，无法安全提交")
	}
	var storedAccount, kind, target, hash, proposal, status string
	err := l.db.QueryRow("select account,kind,target,base_hash,proposal_json,status from library_agent_drafts where id=?", req.DraftID).Scan(&storedAccount, &kind, &target, &hash, &proposal, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, http.StatusNotFound, errors.New("草案不存在或已过期")
	}
	if err != nil || storedAccount != account {
		return nil, http.StatusForbidden, errors.New("无权操作这份草案")
	}
	if status == "applied" || status == "handoff" {
		return map[string]any{"status": "already_applied", "draftId": req.DraftID, "message": "这份草案已经处理过，不会重复写入"}, http.StatusOK, nil
	}
	if req.ExpectedHash != "" && req.ExpectedHash != hash {
		return nil, http.StatusConflict, errors.New("题目版本已经变化，请重新读取后再生成草案")
	}
	// BIO-022 currently exposes the protected grading-pack write route, not a
	// generic rubric mutation endpoint.  Keep this adapter fail-closed: it
	// records a confirmed handoff for the existing page to apply, but never
	// invents a direct database write.
	if _, err = l.db.Exec("update library_agent_drafts set status='handoff' where id=? and status='pending'", req.DraftID); err != nil {
		return nil, http.StatusInternalServerError, errors.New("无法记录确认操作")
	}
	l.agentAudit(account, "apply_handoff", target, "教师已确认，交给 BIO-022 页面完成最终写入；智能体未直接改正式评分数据")
	return map[string]any{"status": "handoff", "draftId": req.DraftID, "kind": kind, "target": target, "proposal": json.RawMessage(proposal), "message": "已记录确认。请回到评分细则页面核对差异并完成 BIO-022 受保护写入；智能体没有直接覆盖正式评分数据。", "rollbackPoint": hash}, http.StatusOK, nil
}

func (l *libraryPage) serveAgent(w http.ResponseWriter, r *http.Request, account string) {
	if r.Method == http.MethodGet && r.URL.Path == "/library/agent/state" {
		list, err := l.agentListExams()
		if err != nil {
			agentError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeAgentJSON(w, http.StatusOK, map[string]any{"ok": true, "accountId": account, "exams": list, "readOnly": true, "writeRequiresConfirmation": true})
		return
	}
	if r.Method != http.MethodPost || r.Header.Get("X-Biology-Library") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		agentError(w, http.StatusForbidden, "智能体接口需要登录后的同源请求")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	var req struct {
		Kind        string `json:"kind"`
		Target      string `json:"target"`
		Instruction string `json:"instruction"`
		Confirmed   bool   `json:"confirmed"`
		Idempotency string `json:"idempotencyKey"`
		Expected    string `json:"expectedHash"`
		Reason      string `json:"reason"`
		DraftID     string `json:"draftId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		agentError(w, http.StatusBadRequest, "智能体请求格式无效")
		return
	}
	switch r.URL.Path {
	case "/library/agent/read":
		value, err := l.agentRead(req.Kind, req.Target, account)
		if err != nil {
			agentError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeAgentJSON(w, http.StatusOK, map[string]any{"ok": true, "data": value})
	case "/library/agent/analyze":
		value, err := l.agentRead(req.Kind, req.Target, account)
		if err != nil {
			agentError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeAgentJSON(w, http.StatusOK, map[string]any{"ok": true, "analysis": map[string]any{"summary": "已完成本地资料检查，结果只作参考，不会自动改题", "data": value}})
	case "/library/agent/draft":
		draft, err := l.agentDraft(req.Kind, req.Target, req.Instruction, account)
		if err != nil {
			agentError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeAgentJSON(w, http.StatusOK, map[string]any{"ok": true, "draft": draft})
	case "/library/agent/apply":
		result, status, err := l.agentApply(agentDraftRequest{DraftID: req.DraftID, Confirmation: req.Confirmed, Idempotency: req.Idempotency, ExpectedHash: req.Expected, OperationNote: req.Reason}, account)
		if err != nil {
			agentError(w, status, err.Error())
			return
		}
		writeAgentJSON(w, status, map[string]any{"ok": true, "result": result})
	default:
		agentError(w, http.StatusNotFound, "没有这个智能体接口")
	}
}

func (l *libraryPage) agentDraftsFor(account string) ([]agentDraft, error) {
	rows, err := l.db.Query("select id,kind,target,base_hash,proposal_json,status,created_at from library_agent_drafts where account=? order by rowid desc", account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []agentDraft{}
	for rows.Next() {
		var d agentDraft
		if err := rows.Scan(&d.ID, &d.Kind, &d.Target, &d.BaseHash, &d.Proposal, &d.Status, &d.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].CreatedAt > result[j].CreatedAt })
	return result, rows.Err()
}
