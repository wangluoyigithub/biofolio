package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func agentTestPage(t *testing.T) *libraryPage {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "agent.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := prepareLibrary(db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into library_records(id,body) values(?,?)`, "paper-a", `{"id":"paper-a","paper":true,"name":"光合作用周测","questions":[{"id":"q-a","stem":"叶绿体在哪里？","answer":"叶绿体","a":"依据细胞结构判断","studentName":"不应出现","score":99,"contentHtml":"<p>叶绿体</p>"}]}`); err != nil {
		t.Fatal(err)
	}
	return &libraryPage{db: db, dirty: make(chan struct{}, 1)}
}

func agentPost(t *testing.T, l *libraryPage, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", path, bytes.NewBufferString(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Biology-Library", "1")
	w := httptest.NewRecorder()
	l.serve(w, r)
	return w
}

func TestAgentReadRedactsSensitiveFields(t *testing.T) {
	l := agentTestPage(t)
	w := agentPost(t, l, "/library/agent/read", `{"kind":"get_question","target":"q-a"}`)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "不应出现") || strings.Contains(w.Body.String(), `"score"`) {
		t.Fatalf("sensitive field leaked: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "叶绿体在哪里") {
		t.Fatal("question stem missing")
	}
}

func TestAgentDraftRequiresConfirmationAndIdempotentWrite(t *testing.T) {
	l := agentTestPage(t)
	w := agentPost(t, l, "/library/agent/draft", `{"kind":"question","target":"q-a","instruction":"生成新的给分条件","proposedRubric":"答到叶绿体并说明其为光合作用场所。"}`)
	if w.Code != 200 {
		t.Fatalf("draft status %d: %s", w.Code, w.Body.String())
	}
	var draftResp struct {
		Draft agentDraft `json:"draft"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &draftResp); err != nil || draftResp.Draft.ID == "" {
		t.Fatalf("bad draft: %s", w.Body.String())
	}
	blocked := agentPost(t, l, "/library/agent/apply", `{"draftId":"`+draftResp.Draft.ID+`","confirmed":false,"idempotencyKey":"x","expectedHash":"`+draftResp.Draft.BaseHash+`","reason":"核对"}`)
	if blocked.Code != 428 {
		t.Fatalf("unconfirmed write was not blocked: %d %s", blocked.Code, blocked.Body.String())
	}
	body := `{"draftId":"` + draftResp.Draft.ID + `","confirmed":true,"idempotencyKey":"x","expectedHash":"` + draftResp.Draft.BaseHash + `","reason":"教师确认评分细则","newRubric":"答到叶绿体并说明其为光合作用场所。"}`
	applied := agentPost(t, l, "/library/agent/apply", body)
	if applied.Code != 200 || !strings.Contains(applied.Body.String(), `"status":"applied"`) {
		t.Fatalf("apply failed: %d %s", applied.Code, applied.Body.String())
	}
	repeat := agentPost(t, l, "/library/agent/apply", body)
	if repeat.Code != 200 || !strings.Contains(repeat.Body.String(), "already_applied") {
		t.Fatalf("repeat was not idempotent: %d %s", repeat.Code, repeat.Body.String())
	}
	var status string
	if err := l.db.QueryRow("select status from library_agent_drafts where id=?", draftResp.Draft.ID).Scan(&status); err != nil || status != "applied" {
		t.Fatalf("unexpected draft status %q: %v", status, err)
	}
	var state string
	if err := l.db.QueryRow("select body from library_state where id=1").Scan(&state); err != nil || !strings.Contains(state, "答到叶绿体") {
		t.Fatalf("new rubric was not persisted: %s %v", state, err)
	}
	var audit int
	if err := l.db.QueryRow("select count(*) from library_agent_audit where operation='apply_rubric'").Scan(&audit); err != nil || audit != 1 {
		t.Fatalf("apply audit missing: %d %v", audit, err)
	}
	rollback := agentPost(t, l, "/library/agent/rollback", `{"draftId":"`+draftResp.Draft.ID+`","confirmed":true,"idempotencyKey":"rollback-1","reason":"教师撤回本次修改"}`)
	if rollback.Code != 200 || !strings.Contains(rollback.Body.String(), `"status":"rolled_back"`) {
		t.Fatalf("rollback failed: %d %s", rollback.Code, rollback.Body.String())
	}
	if err := l.db.QueryRow("select body from library_state where id=1").Scan(&state); err != nil || strings.Contains(state, "答到叶绿体") {
		t.Fatalf("rollback did not restore old rubric: %s %v", state, err)
	}
}

func TestAgentWritePreservesOldPrintedPack(t *testing.T) {
	l := agentTestPage(t)
	pack := `{"schemaVersion":"2.1","paper":{"paper_id":"paper-a"},"questions":[{"no":1,"rule_text":"旧印卷口径"}]}`
	if _, err := l.db.Exec(`insert into library_grading_packs(paper_id,account,edition_id,schema_version,raw_json,updated_at) values(?,?,?,?,?,?)`, "paper-a", "admin", "ed-old", "2.1", pack, "2026-12-20T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	w := agentPost(t, l, "/library/agent/draft", `{"kind":"question","target":"q-a","instruction":"修改评分细则","proposedRubric":"新卷给分条件"}`)
	var d struct {
		Draft agentDraft `json:"draft"`
	}
	if json.Unmarshal(w.Body.Bytes(), &d) != nil || d.Draft.ID == "" {
		t.Fatalf("bad draft: %s", w.Body.String())
	}
	body := `{"draftId":"` + d.Draft.ID + `","confirmed":true,"idempotencyKey":"pack-safe-1","expectedHash":"` + d.Draft.BaseHash + `","reason":"更新评分细则","newRubric":"新卷给分条件"}`
	if got := agentPost(t, l, "/library/agent/apply", body); got.Code != 200 {
		t.Fatalf("apply with old pack failed: %d %s", got.Code, got.Body.String())
	}
	var gotPack string
	if err := l.db.QueryRow("select raw_json from library_grading_packs where paper_id=?", "paper-a").Scan(&gotPack); err != nil || gotPack != pack {
		t.Fatalf("old printed pack changed: %q %v", gotPack, err)
	}
}

func TestAgentRejectsNonJSONAndWrongMethod(t *testing.T) {
	l := agentTestPage(t)
	r := httptest.NewRequest("POST", "/library/agent/read", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	l.serve(w, r)
	if w.Code != 403 {
		t.Fatalf("wrong content type accepted: %d", w.Code)
	}
	r = httptest.NewRequest("GET", "/library/agent/read", nil)
	w = httptest.NewRecorder()
	l.serve(w, r)
	if w.Code != 403 {
		t.Fatalf("wrong method accepted: %d", w.Code)
	}
}
