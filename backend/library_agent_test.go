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
	db.SetMaxOpenConns(1)
	if err := prepareLibrary(db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into library_records(id,body) values(?,?)`, "paper-a", `{"id":"paper-a","paper":true,"name":"光合作用周测","questions":[{"id":"q-a","stem":"叶绿体在哪里？","answer":"叶绿体","a":"依据细胞结构判断","rubric":"旧评分细则：答出叶绿体即可。","studentName":"不应出现","score":99,"contentHtml":"<p>叶绿体</p>"}]}`); err != nil {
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

func TestAgentEffectiveRubricReadbackPreservesOriginal(t *testing.T) {
	l := agentTestPage(t)
	readRubric := func() map[string]any {
		w := agentPost(t, l, "/library/agent/read", `{"kind":"get_rubric","target":"q-a"}`)
		if w.Code != 200 {
			t.Fatalf("get_rubric status %d: %s", w.Code, w.Body.String())
		}
		var resp struct {
			OK   bool           `json:"ok"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || !resp.OK {
			t.Fatalf("bad get_rubric response: %s %v", w.Body.String(), err)
		}
		return resp.Data
	}
	before := readRubric()
	if before["rubric"] != "旧评分细则：答出叶绿体即可。" || before["rubricSource"] != "question" {
		t.Fatalf("unexpected initial rubric: %#v", before)
	}
	w := agentPost(t, l, "/library/agent/draft", `{"kind":"question","target":"q-a","instruction":"修改评分细则","proposedRubric":"新评分细则"}`)
	var draftResp struct {
		Draft agentDraft `json:"draft"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &draftResp); err != nil || draftResp.Draft.ID == "" {
		t.Fatalf("bad draft: %s", w.Body.String())
	}
	body := `{"draftId":"` + draftResp.Draft.ID + `","confirmed":true,"idempotencyKey":"rubric-readback-1","expectedHash":"` + draftResp.Draft.BaseHash + `","reason":"教师确认评分细则","newRubric":"新评分细则：1. 叶绿体是光合作用场所；2. 光反应与暗反应均在此完成。"}`
	unconfirmed := agentPost(t, l, "/library/agent/apply", `{"draftId":"`+draftResp.Draft.ID+`","confirmed":false,"idempotencyKey":"rubric-readback-1","expectedHash":"`+draftResp.Draft.BaseHash+`","reason":"教师确认评分细则","newRubric":"新评分细则：1. 叶绿体是光合作用场所；2. 光反应与暗反应均在此完成。"}`)
	if unconfirmed.Code != 428 {
		t.Fatalf("unconfirmed apply must stay blocked: %d %s", unconfirmed.Code, unconfirmed.Body.String())
	}
	if got := readRubric(); got["rubric"] != "旧评分细则：答出叶绿体即可。" {
		t.Fatalf("unconfirmed write changed effective rubric: %#v", got)
	}
	applied := agentPost(t, l, "/library/agent/apply", body)
	if applied.Code != 200 || !strings.Contains(applied.Body.String(), `"status":"applied"`) {
		t.Fatalf("apply failed: %d %s", applied.Code, applied.Body.String())
	}
	after := readRubric()
	if after["rubric"] != "新评分细则：1. 叶绿体是光合作用场所；2. 光反应与暗反应均在此完成。" ||
		after["effectiveRubric"] != after["rubric"] || after["rubricSource"] != "agent" ||
		after["originalRubric"] != "旧评分细则：答出叶绿体即可。" {
		t.Fatalf("effective rubric readback mismatch: %#v", after)
	}
	// get_question must keep the original rubric field while surfacing the effective one.
	qw := agentPost(t, l, "/library/agent/read", `{"kind":"get_question","target":"q-a"}`)
	var qresp struct {
		OK   bool `json:"ok"`
		Data struct {
			Question map[string]any `json:"question"`
		} `json:"data"`
	}
	if err := json.Unmarshal(qw.Body.Bytes(), &qresp); err != nil || !qresp.OK || qresp.Data.Question["rubric"] != "旧评分细则：答出叶绿体即可。" ||
		qresp.Data.Question["effectiveRubric"] != after["rubric"] || qresp.Data.Question["rubricSource"] != "agent" {
		t.Fatalf("get_question effective rubric mismatch: %s", qw.Body.String())
	}
	var recordBody string
	if err := l.db.QueryRow("select body from library_records where id=?", "paper-a").Scan(&recordBody); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(recordBody, "旧评分细则：答出叶绿体即可。") || strings.Contains(recordBody, "新评分细则：1.") {
		t.Fatalf("original question record was overwritten: %s", recordBody)
	}
	repeat := agentPost(t, l, "/library/agent/apply", body)
	if repeat.Code != 200 || !strings.Contains(repeat.Body.String(), "already_applied") {
		t.Fatalf("repeat apply not idempotent: %d %s", repeat.Code, repeat.Body.String())
	}
	rb := agentPost(t, l, "/library/agent/rollback", `{"draftId":"`+draftResp.Draft.ID+`","confirmed":true,"idempotencyKey":"rubric-readback-rollback","reason":"撤回本次修改"}`)
	if rb.Code != 200 || !strings.Contains(rb.Body.String(), `"status":"rolled_back"`) {
		t.Fatalf("rollback failed: %d %s", rb.Code, rb.Body.String())
	}
	restored := readRubric()
	if restored["rubric"] != "旧评分细则：答出叶绿体即可。" || restored["rubricSource"] != "question" {
		t.Fatalf("rollback did not restore effective rubric: %#v", restored)
	}
}

func TestAgentVersionConflictBlocksStaleDraft(t *testing.T) {
	l := agentTestPage(t)
	makeDraft := func() agentDraft {
		w := agentPost(t, l, "/library/agent/draft", `{"kind":"question","target":"q-a","instruction":"修改评分细则","proposedRubric":"草稿"}`)
		var resp struct {
			Draft agentDraft `json:"draft"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Draft.ID == "" {
			t.Fatalf("draft failed: %d %s", w.Code, w.Body.String())
		}
		return resp.Draft
	}
	d1, d2 := makeDraft(), makeDraft()
	apply := func(d agentDraft, key, rubric string) *httptest.ResponseRecorder {
		return agentPost(t, l, "/library/agent/apply", `{"draftId":"`+d.ID+`","confirmed":true,"idempotencyKey":"`+key+`","expectedHash":"`+d.BaseHash+`","reason":"教师确认","newRubric":"`+rubric+`"}`)
	}
	if got := apply(d1, "conflict-1", "第一版评分细则"); got.Code != 200 {
		t.Fatalf("first apply failed: %d %s", got.Code, got.Body.String())
	}
	stale := apply(d2, "conflict-2", "第二版评分细则")
	if stale.Code != 409 || !strings.Contains(stale.Body.String(), "版本已经变化") {
		t.Fatalf("stale draft was not blocked: %d %s", stale.Code, stale.Body.String())
	}
	var state string
	if err := l.db.QueryRow("select body from library_state where id=1").Scan(&state); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(state, "第一版评分细则") || strings.Contains(state, "第二版评分细则") {
		t.Fatalf("stale apply changed state: %s", state)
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
