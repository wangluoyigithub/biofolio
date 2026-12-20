package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func setupGradingChannelTestApp(t *testing.T, withAccount bool) (*libraryPage, http.Handler, *libraryAccount) {
	t.Helper()
	dir := t.TempDir()
	db, err := openLibraryDB(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if err := prepareLibrary(db); err != nil {
		t.Fatal(err)
	}
	var acc *libraryAccount
	if withAccount {
		acc, err = openLibraryAccount(dir, "admin-pass-123")
		if err != nil {
			t.Fatal(err)
		}
		if err := acc.updateWithID("", "teacherA", "teacherA-pass-1", "M-A"); err != nil {
			t.Fatal(err)
		}
		if err := acc.updateWithID("", "teacherB", "teacherB-pass-1", "M-B"); err != nil {
			t.Fatal(err)
		}
	}
	l := &libraryPage{
		db:         db,
		account:    acc,
		dir:        dir,
		page:       []byte(`<!doctype html><html><head><title>test</title></head><body>ok</body></html>`),
		dirty:      make(chan struct{}, 1),
		recordsOut: map[string]recordsReply{},
	}
	h := libraryLoginWithIDLookup(acc, l.reservedMemberID, http.HandlerFunc(l.serve))
	return l, h, acc
}

func loginTestCookie(t *testing.T, h http.Handler, user, pass string) *http.Cookie {
	t.Helper()
	form := url.Values{"username": {user}, "password": {pass}}
	req := httptest.NewRequest(http.MethodPost, "/biology/login", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login(%s) failed: status=%d body=%s", user, rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("login(%s) returned no cookie", user)
	}
	return cookies[0]
}

func assertSecurityHeaders(t *testing.T, h http.Header) {
	t.Helper()
	want := map[string]string{
		"Cache-Control":          "no-store",
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "same-origin",
	}
	for k, v := range want {
		if got := h.Get(k); got != v {
			t.Fatalf("header %s = %q, want %q", k, got, v)
		}
	}
}

func sampleGradingPackJSON(paperID string, extraNote string) string {
	return `{"schemaVersion":"2.1","examId":"` + paperID + `","pageCount":4,"paper":{"paper_id":"` + paperID + `","title":"高一生物周测","page_count":4,"student_id_digits":4},"objectiveAnswerGrid":{"anchorToken":"BFGRID0","page":1,"columnsPerRow":10},"questions":[{"no":1,"type":"single","score":2,"answer":"A"},{"no":2,"type":"blank","score":2,"blanks":[{"index":1,"score":2,"accepted":["叶绿体","叶绿体基质"],"rule_text":"` + extraNote + `"}]}]}`
}

func sampleModernGradingPackJSON(paperID string) string {
	// BIO-014 current pack shape: no answer_box / objectiveAnswerGrid / BFGRID0; choice answers are
	// graded solely via mark_style=bracket_letter_v1 + choice_marks_with_mm, while questions[] keeps
	// no/type/score/answer complete.
	return `{"schemaVersion":"2.1","examId":"` + paperID + `","pageCount":4,"paper":{"paper_id":"` + paperID + `","title":"高一生物周测","page_count":4,"student_id_digits":4},"mark_style":"bracket_letter_v1","id_marks_with_mm":[{"digit_index":1,"digit":0,"page":1,"x":74.76,"y":34.55,"w":4.6,"h":4.2}],"choice_marks_with_mm":[{"question_no":1,"option":"A","page":1,"x":15.26,"y":87.08,"w":4.6,"h":4.2}],"questions":[{"no":1,"type":"single","score":2,"page":1,"answer":"A","answer_source":"choice_marks_with_mm"},{"no":2,"type":"blank","score":2,"page":1,"blanks":[{"index":1,"score":2,"accepted":["叶绿体"]}]}]}`
}

func TestGradingChannelDisabledWithoutToken(t *testing.T) {
	t.Setenv("BIOLOGY_INTEGRATION_TOKEN", "   ")

	_, hWithAcc, _ := setupGradingChannelTestApp(t, true)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/biology/api/v1/grading-packs/5E189D8EE1"},
		{http.MethodPost, "/biology/api/v1/grading-stats/5E189D8EE1"},
		{http.MethodGet, "/biology/api/v1/unknown"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer anything")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		hWithAcc.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("account mode %s %s: status=%d want 503 body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		assertSecurityHeaders(t, rec.Header())
		var resp map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("invalid json response: %v", err)
		}
		if resp["error"] != "integration_disabled" || resp["message"] != "外部批改通道未启用" {
			t.Fatalf("unexpected 503 payload: %v", resp)
		}
	}

	_, hNoAcc, _ := setupGradingChannelTestApp(t, false)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/grading-packs/5E189D8EE1"},
		{http.MethodPost, "/api/v1/grading-stats/5E189D8EE1"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		hNoAcc.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("local mode %s %s: status=%d want 503 body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		assertSecurityHeaders(t, rec.Header())
	}
}

func TestGradingChannelBearerAuthAndWhitelistIsolation(t *testing.T) {
	const token = "bio-secret-token-9f8a7b"
	t.Setenv("BIOLOGY_INTEGRATION_TOKEN", token)
	_, h, _ := setupGradingChannelTestApp(t, true)

	// Missing, wrong scheme, or wrong Bearer token must return 401 JSON.
	badAuths := []string{"", "Basic dGVzdDp0ZXN0", "Bearer ", "Bearer wrong-token", "Token " + token, token}
	for _, auth := range badAuths {
		for _, tc := range []struct{ method, path string }{
			{http.MethodGet, "/biology/api/v1/grading-packs/5E189D8EE1"},
			{http.MethodPost, "/biology/api/v1/grading-stats/5E189D8EE1"},
		} {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"batch_id":"b1","stats":[{"n":1,"total":1,"missed":0}]}`))
			req.Header.Set("Content-Type", "application/json")
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("auth=%q %s %s: status=%d want 401", auth, tc.method, tc.path, rec.Code)
			}
			assertSecurityHeaders(t, rec.Header())
			var resp map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp["error"] != "unauthorized" {
				t.Fatalf("auth=%q expected unauthorized json, got %s", auth, rec.Body.String())
			}
		}
	}

	// Strict whitelist isolation: even with the VALID Bearer token, EVERY non-whitelisted route must return 401.
	forbiddenWithBearer := []struct{ method, path string }{
		{http.MethodGet, "/biology/library/backup"},
		{http.MethodGet, "/biology/library/records"},
		{http.MethodGet, "/biology/library/offline"},
		{http.MethodPost, "/biology/library/state"},
		{http.MethodPost, "/biology/library/personal"},
		{http.MethodPost, "/biology/library/ai"},
		{http.MethodGet, "/biology/account"},
		{http.MethodPost, "/biology/members"},
		{http.MethodPost, "/biology/member"},
		{http.MethodGet, "/biology/library/grading-stats?paperId=5E189D8EE1"},
		{http.MethodGet, "/biology/library/grading-pack/status?paper_id=5E189D8EE1"},
		{http.MethodPost, "/biology/library/grading-pack"},
		{http.MethodGet, "/biology/api/v1/other"},
		{http.MethodPost, "/biology/api/v1/grading-packs/5E189D8EE1"},
		{http.MethodGet, "/biology/api/v1/grading-stats/5E189D8EE1"},
		{http.MethodGet, "/biology/api/v1/grading-packs/../../library/backup"},
		{http.MethodGet, "/api/v1/grading-packs/5E189D8EE1"},
	}
	for _, tc := range forbiddenWithBearer {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Biology-Library", "1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("whitelist breach: %s %s with valid Bearer returned %d (want 401), body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
		assertSecurityHeaders(t, rec.Header())
	}

	// Also verify local no-account mode enforces Bearer auth on /api/v1/*.
	_, hNoAcc, _ := setupGradingChannelTestApp(t, false)
	reqNoAuth := httptest.NewRequest(http.MethodGet, "/api/v1/grading-packs/5E189D8EE1", nil)
	recNoAuth := httptest.NewRecorder()
	hNoAcc.ServeHTTP(recNoAuth, reqNoAuth)
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("local mode without token: status=%d want 401", recNoAuth.Code)
	}
	assertSecurityHeaders(t, recNoAuth.Header())
}

func TestGradingPackSyncAndMachinePull(t *testing.T) {
	const token = "bio-sync-token-12345"
	t.Setenv("BIOLOGY_INTEGRATION_TOKEN", token)
	_, h, _ := setupGradingChannelTestApp(t, true)

	adminCookie := loginTestCookie(t, h, "teacher", "admin-pass-123")
	cookieA := loginTestCookie(t, h, "teacherA", "teacherA-pass-1")
	cookieB := loginTestCookie(t, h, "teacherB", "teacherB-pass-1")

	webPost := func(c *http.Cookie, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/biology/library/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Biology-Library", "1")
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	machineGet := func(paperID string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/biology/api/v1/grading-packs/"+paperID, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Seed personal editions for teacherA, teacherB, and admin.
	if rec := webPost(cookieA, "personal", `{"bag":[],"editions":[{"id":"ed-a","name":"A卷","ids":["q1","q2"]}]}`); rec.Code != 204 {
		t.Fatalf("seed teacherA personal failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := webPost(cookieB, "personal", `{"bag":[],"editions":[{"id":"ed-b","name":"B卷","ids":["q1"]}]}`); rec.Code != 204 {
		t.Fatalf("seed teacherB personal failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := webPost(adminCookie, "personal", `{"bag":[],"editions":[{"id":"ed-admin","name":"管卷","ids":["q1"]}]}`); rec.Code != 204 {
		t.Fatalf("seed admin personal failed: %d %s", rec.Code, rec.Body.String())
	}

	// 1. Unsynced paper returns 404 + grading_pack_not_synced.
	rec404 := machineGet("5E189D8EE1")
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("unsynced pack: status=%d want 404 body=%s", rec404.Code, rec404.Body.String())
	}
	assertSecurityHeaders(t, rec404.Header())
	var miss map[string]string
	if err := json.Unmarshal(rec404.Body.Bytes(), &miss); err != nil {
		t.Fatal(err)
	}
	if miss["error"] != "grading_pack_not_synced" || miss["paper_id"] != "5E189D8EE1" || !strings.Contains(miss["message"], "同步批改包") {
		t.Fatalf("unexpected 404 payload: %v", miss)
	}

	// 2. Invalid paper_id on machine GET returns 400 JSON.
	for _, badID := range []string{"5e189d8ee1", "12345", "ZZZZZZZZZZ", "5E189D8EE10"} {
		rec := machineGet(badID)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad paper_id %q: status=%d want 400", badID, rec.Code)
		}
	}

	// 3. Invalid payloads on web POST /library/grading-pack.
	if rec := webPost(cookieA, "grading-pack", `{"editionId":"","pack":`+sampleGradingPackJSON("5E189D8EE1", "r1")+`}`); rec.Code != 400 {
		t.Fatalf("empty editionId should be 400, got %d", rec.Code)
	}
	if rec := webPost(cookieA, "grading-pack", `{"editionId":"ed-a","pack":{"schemaVersion":"2.0","paper":{"paper_id":"5E189D8EE1"},"questions":[{"no":1}]}}`); rec.Code != 400 {
		t.Fatalf("wrong schemaVersion should be 400, got %d", rec.Code)
	}
	if rec := webPost(cookieA, "grading-pack", `{"editionId":"ed-a","pack":{"schemaVersion":"2.1","paper":{"paper_id":"5e189d8ee1"},"questions":[{"no":1}]}}`); rec.Code != 400 {
		t.Fatalf("lowercase paper_id should be 400, got %d", rec.Code)
	}
	if rec := webPost(cookieA, "grading-pack", `{"editionId":"ed-a","pack":{"schemaVersion":"2.1","paper":{"paper_id":"5E189D8EE1"},"questions":[]}}`); rec.Code != 400 {
		t.Fatalf("empty questions should be 400, got %d", rec.Code)
	}

	// 4. Cross-teacher edition forgery (teacherB using teacherA's editionId) -> 403.
	if rec := webPost(cookieB, "grading-pack", `{"editionId":"ed-a","pack":`+sampleGradingPackJSON("5E189D8EE1", "forged")+`}`); rec.Code != 403 {
		t.Fatalf("cross-teacher editionId should be 403, got %d %s", rec.Code, rec.Body.String())
	}

	// 5. Teacher A syncs valid v2.1 pack -> 200.
	packV1 := sampleGradingPackJSON("5E189D8EE1", "答出叶绿体得2分")
	recSync := webPost(cookieA, "grading-pack", `{"editionId":"ed-a","pack":`+packV1+`}`)
	if recSync.Code != http.StatusOK {
		t.Fatalf("valid sync failed: %d %s", recSync.Code, recSync.Body.String())
	}
	var syncResp map[string]any
	if err := json.Unmarshal(recSync.Body.Bytes(), &syncResp); err != nil || syncResp["ok"] != true || syncResp["paperId"] != "5E189D8EE1" || syncResp["updatedAt"] == "" {
		t.Fatalf("unexpected sync response: %s", recSync.Body.String())
	}

	// 6. Machine GET returns exact raw JSON verbatim!
	recPull := machineGet("5E189D8EE1")
	if recPull.Code != http.StatusOK {
		t.Fatalf("machine pull failed: %d %s", recPull.Code, recPull.Body.String())
	}
	assertSecurityHeaders(t, recPull.Header())
	if ct := recPull.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("unexpected content-type: %q", ct)
	}
	if recPull.Body.String() != packV1 {
		t.Fatalf("pulled JSON differs from original:\ngot:  %s\nwant: %s", recPull.Body.String(), packV1)
	}

	// 7. Teacher B with their OWN editionId trying to overwrite Teacher A's paper_id -> 403!
	if rec := webPost(cookieB, "grading-pack", `{"editionId":"ed-b","pack":`+sampleGradingPackJSON("5E189D8EE1", "hijack")+`}`); rec.Code != 403 {
		t.Fatalf("cross-teacher paper_id hijack should be 403, got %d %s", rec.Code, rec.Body.String())
	}

	// 8. Teacher A changes substantive pack content without confirmation -> 409 protected.
	packV2 := sampleGradingPackJSON("5E189D8EE1", "更新细则：叶绿体或叶绿体基质均得2分")
	recConflict := webPost(cookieA, "grading-pack", `{"editionId":"ed-a","pack":`+packV2+`}`)
	if recConflict.Code != http.StatusConflict {
		t.Fatalf("substantive overwrite without confirm should be 409, got %d %s", recConflict.Code, recConflict.Body.String())
	}
	var conflictResp map[string]any
	if err := json.Unmarshal(recConflict.Body.Bytes(), &conflictResp); err != nil {
		t.Fatal(err)
	}
	if conflictResp["code"] != "pack_exists" || conflictResp["updatedAt"] == "" || conflictResp["error"] != "该试卷编号已有批改包或阅卷成绩，直接覆盖会影响已印出旧卷的阅卷口径" {
		t.Fatalf("unexpected 409 payload: %v", conflictResp)
	}
	// Explicit confirmation allows the overwrite and updated JSON is returned.
	if rec := webPost(cookieA, "grading-pack", `{"editionId":"ed-a","confirmOverwrite":true,"pack":`+packV2+`}`); rec.Code != http.StatusOK {
		t.Fatalf("confirmed update failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := machineGet("5E189D8EE1"); rec.Code != 200 || rec.Body.String() != packV2 {
		t.Fatalf("updated pack not returned verbatim: %d %s", rec.Code, rec.Body.String())
	}

	// 9. Admin owning ed-admin can overwrite even an existing paper_id with explicit confirmation.
	packAdmin := sampleGradingPackJSON("5E189D8EE1", "管理员修订")
	if rec := webPost(adminCookie, "grading-pack", `{"editionId":"ed-admin","confirmOverwrite":true,"pack":`+packAdmin+`}`); rec.Code != http.StatusOK {
		t.Fatalf("admin confirmed overwrite should succeed, got %d %s", rec.Code, rec.Body.String())
	}

	// 10. Current (BIO-014) pack without answer_box/objectiveAnswerGrid/BFGRID0 syncs and pulls verbatim.
	modern := sampleModernGradingPackJSON("5E189D8EE1")
	if rec := webPost(adminCookie, "grading-pack", `{"editionId":"ed-admin","confirmOverwrite":true,"pack":`+modern+`}`); rec.Code != http.StatusOK {
		t.Fatalf("modern pack sync should succeed, got %d %s", rec.Code, rec.Body.String())
	}
	recModern := machineGet("5E189D8EE1")
	if recModern.Code != http.StatusOK || recModern.Body.String() != modern {
		t.Fatalf("modern pack pull mismatch: %d %s", recModern.Code, recModern.Body.String())
	}
	if strings.Contains(recModern.Body.String(), "answer_box") || strings.Contains(recModern.Body.String(), "objectiveAnswerGrid") || strings.Contains(recModern.Body.String(), "BFGRID0") {
		t.Fatalf("modern pack must not carry legacy answer grid fields: %s", recModern.Body.String())
	}
	if !strings.Contains(recModern.Body.String(), `"mark_style":"bracket_letter_v1"`) || !strings.Contains(recModern.Body.String(), `"choice_marks_with_mm"`) {
		t.Fatalf("modern pack missing bracket-mark contract fields: %s", recModern.Body.String())
	}
}

func TestGradingStatsPushIdempotentAndWeightedAggregation(t *testing.T) {
	const token = "bio-stats-token-xyz"
	t.Setenv("BIOLOGY_INTEGRATION_TOKEN", token)
	_, h, _ := setupGradingChannelTestApp(t, true)
	adminCookie := loginTestCookie(t, h, "teacher", "admin-pass-123")

	push := func(paperID, ct, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/biology/api/v1/grading-stats/"+paperID, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Reject bad paper_id and bad Content-Type.
	if rec := push("bad-id", "application/json", `{"batch_id":"b1","stats":[{"n":1,"total":10,"missed":2}]}`); rec.Code != 400 {
		t.Fatalf("bad paper_id: got %d want 400", rec.Code)
	}
	if rec := push("5E189D8EE1", "text/plain", `{"batch_id":"b1","stats":[{"n":1,"total":10,"missed":2}]}`); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("bad content-type: got %d want 415", rec.Code)
	}

	// Reject unknown fields & student PII fields strictly with 400!
	piiPayloads := []string{
		`{"batch_id":"B-20261126-092530-001","class_name":"高三1班","students":[{"id":"1001","name":"张三"}],"stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"B-20261126-092530-001","class_name":"高三1班","student_id":"1001","stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"B-20261126-092530-001","class_name":"高三1班","student_name":"张三","stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"B-20261126-092530-001","name":"张三","stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"B-20261126-092530-001","学号":"1001","stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"B-20261126-092530-001","姓名":"张三","stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"B-20261126-092530-001","answers":{"1":"A"},"stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"B-20261126-092530-001","details":[],"stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"B-20261126-092530-001","records":[],"stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"B-20261126-092530-001","stats":[{"n":1,"total":10,"missed":2,"student_name":"张三"}]}`,
		`{"batch_id":"B-20261126-092530-001","stats":[{"n":1,"total":10,"missed":2,"unknown_field":1}]}`,
	}
	for i, payload := range piiPayloads {
		if rec := push("5E189D8EE1", "application/json", payload); rec.Code != http.StatusBadRequest {
			t.Fatalf("PII/unknown payload #%d accepted with %d: %s", i, rec.Code, payload)
		}
	}

	// Reject malformed / invalid field values & trailing JSON tokens (including invalid class_name).
	invalidPayloads := []string{
		`{"batch_id":"","stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"bad\nctrl","stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"` + strings.Repeat("a", 129) + `","stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"B-20261126-092530-001","class_name":"` + strings.Repeat("班", 65) + `","stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"B-20261126-092530-001","class_name":"高三\t1班","stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"b1","pushed_at":"not-a-time","stats":[{"n":1,"total":10,"missed":2}]}`,
		`{"batch_id":"b1","stats":[]}`,
		`{"batch_id":"b1","stats":[{"n":0,"total":10,"missed":2}]}`,
		`{"batch_id":"b1","stats":[{"n":1,"total":10,"missed":2},{"n":1,"total":10,"missed":3}]}`,
		`{"batch_id":"b1","stats":[{"n":1,"missed":2}]}`,
		`{"batch_id":"b1","stats":[{"n":1,"total":10}]}`,
		`{"batch_id":"b1","stats":[{"n":1,"total":10,"missed":11}]}`,
		`{"batch_id":"b1","stats":[{"n":1,"total":10,"missed":-1}]}`,
		`{"batch_id":"b1","stats":[{"n":1,"total":10,"missed":2,"lossRate":1.2}]}`,
		`{"batch_id":"b1","stats":[{"n":1,"total":10,"missed":2,"lossRate":-0.1}]}`,
		`{"batch_id":"b1","stats":[{"n":1,"total":10,"missed":2,"max":-1}]}`,
		`{"batch_id":"b1","stats":[{"n":1,"total":10,"missed":2,"max":4,"mean":4.5}]}`,
		`{"batch_id":"b1","stats":[{"n":1,"total":10,"missed":2}]}{"extra":1}`,
	}
	for i, payload := range invalidPayloads {
		if rec := push("5E189D8EE1", "application/json", payload); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid payload #%d got %d want 400: %s", i, rec.Code, payload)
		}
	}

	// Unequal class sizes (30 students vs 50 students) with string batch_code & class_name:
	// Batch 1 ("B-20261126-092530-001", "高三1班", 30 students):
	//   Q1 (mean + max): max=10, mean=8.0, lossRate=0.20, missed=6
	//   Q2 (lossRate only, no mean/max): lossRate=0.20, missed=15 (partial-credit multi-choice)
	//   Q3 (neither mean nor lossRate): missed=6 / 30
	batch1 := `{
		"batch_id": "B-20261126-092530-001",
		"class_name": "高三1班",
		"pushed_at": "2026-11-26T09:25:30+08:00",
		"stats": [
			{"n": 1, "total": 30, "missed": 6, "max": 10, "mean": 8.0, "lossRate": 0.2},
			{"n": 2, "total": 30, "missed": 15, "lossRate": 0.2},
			{"n": 3, "total": 30, "missed": 6}
		]
	}`
	rec1 := push("5E189D8EE1", "application/json; charset=utf-8", batch1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("batch1 push failed: %d %s", rec1.Code, rec1.Body.String())
	}
	assertSecurityHeaders(t, rec1.Header())

	// Batch 2 ("B-20261126-101500-002", "高三2班", 50 students):
	//   Q1 (mean + max): max=10, mean=4.0, lossRate=0.60, missed=30
	//   Q2 (lossRate only, no mean/max): lossRate=0.60, missed=45
	//   Q3 (neither mean nor lossRate): missed=30 / 50
	batch2 := `{
		"batch_id": "B-20261126-101500-002",
		"class_name": "高三2班",
		"pushed_at": "2026-11-26T10:15:00+08:00",
		"stats": [
			{"n": 1, "total": 50, "missed": 30, "max": 10, "mean": 4.0, "lossRate": 0.6},
			{"n": 2, "total": 50, "missed": 45, "lossRate": 0.6},
			{"n": 3, "total": 50, "missed": 30}
		]
	}`
	rec2 := push("5E189D8EE1", "application/json", batch2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("batch2 push failed: %d %s", rec2.Code, rec2.Body.String())
	}
	var pushResp machineGradingStatsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &pushResp); err != nil {
		t.Fatal(err)
	}
	if !pushResp.OK || pushResp.PaperID != "5E189D8EE1" || pushResp.BatchID != "B-20261126-101500-002" || pushResp.ClassName != "高三2班" || pushResp.BatchCount != 2 {
		t.Fatalf("unexpected push response header: %+v", pushResp)
	}
	if len(pushResp.Stats) != 3 {
		t.Fatalf("want 3 aggregated questions, got %d", len(pushResp.Stats))
	}

	// Q1: total=80, missed=36
	//   Weighted mean = (8.0*30 + 4.0*50)/80 = 440/80 = 5.5 (NOT unweighted 6.0!)
	//   Weighted lossRate = 1 - 5.5/10 = 0.45 (NOT unweighted 0.40!)
	q1 := pushResp.Stats[0]
	if q1.N != 1 || q1.Total != 80 || q1.Missed != 36 || q1.Mean == nil || math.Abs(*q1.Mean-5.5) > 1e-6 || q1.LossRate == nil || math.Abs(*q1.LossRate-0.45) > 1e-6 {
		t.Fatalf("unexpected Q1 weighted aggregate: %+v", q1)
	}
	if math.Abs(*q1.LossRate-0.4) < 1e-3 || math.Abs(*q1.Mean-6.0) < 1e-3 {
		t.Fatalf("Q1 appears to use unweighted arithmetic average instead of total-weighted average: %+v", q1)
	}

	// Q2 (lossRate-only without mean/max):
	//   Weighted lossRate = (0.2*30 + 0.6*50)/80 = 36/80 = 0.45 (NOT unweighted 0.40 and NOT missed/total 60/80=0.75!)
	q2 := pushResp.Stats[1]
	if q2.N != 2 || q2.Total != 80 || q2.Missed != 60 || q2.Mean != nil || q2.LossRate == nil || math.Abs(*q2.LossRate-0.45) > 1e-6 {
		t.Fatalf("unexpected Q2 lossRate-weighted aggregate: %+v", q2)
	}

	// Q3 (no mean, no lossRate): fallback missed/total = 36/80 = 0.45
	q3 := pushResp.Stats[2]
	if q3.N != 3 || q3.Total != 80 || q3.Missed != 36 || q3.Mean != nil || q3.LossRate == nil || math.Abs(*q3.LossRate-0.45) > 1e-6 {
		t.Fatalf("unexpected Q3 fallback aggregate: %+v", q3)
	}

	// Idempotent re-push of B-20261126-092530-001 (e.g. unlocked & re-committed with updated class_name & scores):
	//   New class-1: total=30, Q1 mean=6.0 -> score=180; class-2: total=50, Q1 mean=4.0 -> score=200
	//   Combined Q1: total=80, weightedMean = 380/80 = 4.75, lossRate = 1 - 4.75/10 = 0.525
	batch1Retry := `{
		"batch_id": "B-20261126-092530-001",
		"class_name": "高三1班（复核）",
		"pushed_at": "2026-11-26T11:30:00+08:00",
		"stats": [
			{"n": 1, "total": 30, "missed": 12, "max": 10, "mean": 6.0, "lossRate": 0.4},
			{"n": 2, "total": 30, "missed": 18, "lossRate": 0.4},
			{"n": 3, "total": 30, "missed": 12}
		]
	}`
	recRetry := push("5E189D8EE1", "application/json", batch1Retry)
	if recRetry.Code != http.StatusOK {
		t.Fatalf("batch1 retry failed: %d %s", recRetry.Code, recRetry.Body.String())
	}
	var retryResp machineGradingStatsResponse
	if err := json.Unmarshal(recRetry.Body.Bytes(), &retryResp); err != nil {
		t.Fatal(err)
	}
	if retryResp.BatchCount != 2 {
		t.Fatalf("idempotent retry should keep batch_count=2, got %d", retryResp.BatchCount)
	}
	q1Retry := retryResp.Stats[0]
	if q1Retry.Total != 80 || q1Retry.Missed != 42 || q1Retry.Mean == nil || math.Abs(*q1Retry.Mean-4.75) > 1e-6 || q1Retry.LossRate == nil || math.Abs(*q1Retry.LossRate-0.525) > 1e-6 {
		t.Fatalf("unexpected Q1 retry aggregate: %+v", q1Retry)
	}

	// Verify admin web GET /biology/library/grading-stats returns className on batches[] and updated aggregate.
	reqWeb := httptest.NewRequest(http.MethodGet, "/biology/library/grading-stats?paperId=5E189D8EE1", nil)
	reqWeb.AddCookie(adminCookie)
	recWeb := httptest.NewRecorder()
	h.ServeHTTP(recWeb, reqWeb)
	if recWeb.Code != http.StatusOK {
		t.Fatalf("web GET grading-stats failed: %d %s", recWeb.Code, recWeb.Body.String())
	}
	var webResp gradingStatsWebResponse
	if err := json.Unmarshal(recWeb.Body.Bytes(), &webResp); err != nil {
		t.Fatal(err)
	}
	if webResp.PaperID != "5E189D8EE1" || webResp.BatchCount != 2 || len(webResp.Batches) != 2 || len(webResp.Stats) != 3 {
		t.Fatalf("unexpected web response: %+v", webResp)
	}
	byBatch := map[string]string{}
	for _, b := range webResp.Batches {
		byBatch[b.BatchID] = b.ClassName
	}
	if byBatch["B-20261126-092530-001"] != "高三1班（复核）" || byBatch["B-20261126-101500-002"] != "高三2班" {
		t.Fatalf("unexpected batches className map: %+v", byBatch)
	}
}

func TestGradingStatsWebPermissionsAndBackupRestore(t *testing.T) {
	const token = "super-secret-never-in-backup-999"
	t.Setenv("BIOLOGY_INTEGRATION_TOKEN", token)
	l, h, _ := setupGradingChannelTestApp(t, true)

	adminCookie := loginTestCookie(t, h, "teacher", "admin-pass-123")
	cookieA := loginTestCookie(t, h, "teacherA", "teacherA-pass-1")
	cookieB := loginTestCookie(t, h, "teacherB", "teacherB-pass-1")

	webPost := func(c *http.Cookie, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/biology/library/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Biology-Library", "1")
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	webGet := func(c *http.Cookie, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/biology/library/"+path, nil)
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	pushStats := func(paperID, body string) {
		req := httptest.NewRequest(http.MethodPost, "/biology/api/v1/grading-stats/"+paperID, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("pushStats(%s) failed: %d %s", paperID, rec.Code, rec.Body.String())
		}
	}

	// Teacher A owns ed-a and syncs 5E189D8EE1.
	if rec := webPost(cookieA, "personal", `{"bag":[],"editions":[{"id":"ed-a","name":"A卷","ids":["q1"]}]}`); rec.Code != 204 {
		t.Fatal(rec.Code)
	}
	if rec := webPost(cookieA, "grading-pack", `{"editionId":"ed-a","pack":`+sampleGradingPackJSON("5E189D8EE1", "r1")+`}`); rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body.String())
	}
	pushStats("5E189D8EE1", `{"batch_id":"B-20261126-092530-001","class_name":"高三1班","stats":[{"n":1,"total":50,"missed":20,"max":2,"mean":1.2,"lossRate":0.4}]}`)
	// Also push stats for an unsynced paper AABBCCDDEE.
	pushStats("AABBCCDDEE", `{"batch_id":"B-20261126-092530-002","class_name":"高三2班","stats":[{"n":1,"total":40,"missed":10,"max":2,"mean":1.5,"lossRate":0.25}]}`)

	// Invalid paperId query -> 400.
	if rec := webGet(cookieA, "grading-stats?paperId=bad"); rec.Code != 400 {
		t.Fatalf("bad paperId should be 400, got %d", rec.Code)
	}
	// Teacher A can read own paper stats.
	if rec := webGet(cookieA, "grading-stats?paperId=5E189D8EE1"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"batchCount":1`) {
		t.Fatalf("teacherA read own stats failed: %d %s", rec.Code, rec.Body.String())
	}
	// Teacher B cannot read Teacher A's paper stats -> 403!
	if rec := webGet(cookieB, "grading-stats?paperId=5E189D8EE1"); rec.Code != 403 {
		t.Fatalf("teacherB should get 403 for teacherA paper, got %d %s", rec.Code, rec.Body.String())
	}
	// Teacher B querying unsynced paper AABBCCDDEE gets empty response (no leak).
	recUnsyncedB := webGet(cookieB, "grading-stats?paperId=AABBCCDDEE")
	if recUnsyncedB.Code != 200 {
		t.Fatalf("teacherB unsynced query: got %d want 200", recUnsyncedB.Code)
	}
	var emptyResp gradingStatsWebResponse
	if err := json.Unmarshal(recUnsyncedB.Body.Bytes(), &emptyResp); err != nil || emptyResp.BatchCount != 0 || len(emptyResp.Batches) != 0 || len(emptyResp.Stats) != 0 {
		t.Fatalf("teacherB leaked unsynced stats: %s", recUnsyncedB.Body.String())
	}
	// Admin can read BOTH synced and unsynced papers!
	if rec := webGet(adminCookie, "grading-stats?paperId=5E189D8EE1"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"batchCount":1`) {
		t.Fatalf("admin read 5E189D8EE1 failed: %d %s", rec.Code, rec.Body.String())
	}
	if rec := webGet(adminCookie, "grading-stats?paperId=AABBCCDDEE"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"batchCount":1`) {
		t.Fatalf("admin read AABBCCDDEE failed: %d %s", rec.Code, rec.Body.String())
	}

	// Backup as admin: must include gradingPacks & gradingStats, and must NEVER leak token.
	recBackup := webGet(adminCookie, "backup")
	if recBackup.Code != 200 {
		t.Fatalf("backup failed: %d", recBackup.Code)
	}
	backupBytes := recBackup.Body.Bytes()
	if bytes.Contains(backupBytes, []byte(token)) {
		t.Fatal("SECURITY VIOLATION: BIOLOGY_INTEGRATION_TOKEN leaked into /library/backup!")
	}
	if !bytes.Contains(backupBytes, []byte(`"gradingPacks"`)) || !bytes.Contains(backupBytes, []byte(`"gradingStats"`)) {
		t.Fatalf("backup missing gradingPacks/gradingStats: %s", backupBytes)
	}

	// Restore onto a fresh DB -> packs and stats must survive.
	db2, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "restored.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if err := prepareLibrary(db2); err != nil {
		t.Fatal(err)
	}
	l2 := &libraryPage{db: db2, dir: t.TempDir(), page: l.page, dirty: make(chan struct{}, 1)}
	reqRestore := httptest.NewRequest(http.MethodPost, "/library/restore", bytes.NewReader(backupBytes))
	reqRestore.Header.Set("X-Biology-Library", "1")
	reqRestore.Header.Set("Content-Type", "application/json")
	recRestore := httptest.NewRecorder()
	l2.serve(recRestore, reqRestore)
	if recRestore.Code != 204 {
		t.Fatalf("restore failed: %d %s", recRestore.Code, recRestore.Body.String())
	}
	reqPull := httptest.NewRequest(http.MethodGet, "/api/v1/grading-packs/5E189D8EE1", nil)
	reqPull.Header.Set("Authorization", "Bearer "+token)
	recPull := httptest.NewRecorder()
	l2.serve(recPull, reqPull)
	if recPull.Code != 200 || !strings.Contains(recPull.Body.String(), `"BFGRID0"`) {
		t.Fatalf("restored grading pack missing: %d %s", recPull.Code, recPull.Body.String())
	}
	reqStats := httptest.NewRequest(http.MethodGet, "/library/grading-stats?paperId=5E189D8EE1", nil)
	reqStats = reqStats.WithContext(context.WithValue(reqStats.Context(), personalKey{}, "M-A"))
	recStats := httptest.NewRecorder()
	l2.serve(recStats, reqStats)
	if recStats.Code != 200 || !strings.Contains(recStats.Body.String(), `"batchCount":1`) || !strings.Contains(recStats.Body.String(), `"className":"高三1班"`) {
		t.Fatalf("restored grading stats missing batch or className: %d %s", recStats.Code, recStats.Body.String())
	}

	// Legacy DB upgrade: pre-existing library_grading_stats table without class_name column is safely migrated by prepareLibrary.
	dbMig, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "migrate.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbMig.Close()
	if _, err := dbMig.Exec(`CREATE TABLE library_grading_stats(paper_id text not null,batch_id text not null,pushed_at text not null,stats_json text not null,updated_at text not null,primary key(paper_id,batch_id));
		INSERT INTO library_grading_stats VALUES('5E189D8EE1','B-LEGACY-001','2026-11-25T08:00:00Z','[{"n":1,"total":40,"missed":8,"max":2,"mean":1.6,"lossRate":0.2}]','2026-11-25T08:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := prepareLibrary(dbMig); err != nil {
		t.Fatalf("prepareLibrary migration failed: %v", err)
	}
	lMig := &libraryPage{db: dbMig}
	batchesMig, statsMig, err := lMig.aggregateGradingStats("5E189D8EE1")
	if err != nil || len(batchesMig) != 1 || batchesMig[0].BatchID != "B-LEGACY-001" || batchesMig[0].ClassName != "" || len(statsMig) != 1 {
		t.Fatalf("migrated aggregate failed: err=%v batches=%+v stats=%+v", err, batchesMig, statsMig)
	}

	// Legacy backup JSON without gradingPacks/gradingStats must still restore cleanly.
	db3, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "legacy.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db3.Close()
	if err := prepareLibrary(db3); err != nil {
		t.Fatal(err)
	}
	l3 := &libraryPage{db: db3, dir: t.TempDir(), page: l.page, dirty: make(chan struct{}, 1)}
	legacy := `{"state":{"good":["q1"]},"records":[{"id":"r1","questions":[{"id":"q1","stem":"s"}]}]}`
	reqLegacy := httptest.NewRequest(http.MethodPost, "/library/restore", strings.NewReader(legacy))
	reqLegacy.Header.Set("X-Biology-Library", "1")
	reqLegacy.Header.Set("Content-Type", "application/json")
	recLegacy := httptest.NewRecorder()
	l3.serve(recLegacy, reqLegacy)
	if recLegacy.Code != 204 {
		t.Fatalf("legacy backup restore failed: %d %s", recLegacy.Code, recLegacy.Body.String())
	}
}

func TestGradingPackStatusEndpoint(t *testing.T) {
	const token = "bio-status-token-abc"
	t.Setenv("BIOLOGY_INTEGRATION_TOKEN", token)
	_, h, _ := setupGradingChannelTestApp(t, true)
	cookieA := loginTestCookie(t, h, "teacherA", "teacherA-pass-1")
	cookieB := loginTestCookie(t, h, "teacherB", "teacherB-pass-1")

	webPost := func(c *http.Cookie, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/biology/library/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Biology-Library", "1")
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	webGet := func(c *http.Cookie, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/biology/library/"+path, nil)
		req.AddCookie(c)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	pushStats := func(body string) {
		req := httptest.NewRequest(http.MethodPost, "/biology/api/v1/grading-stats/5E189D8EE1", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("pushStats failed: %d %s", rec.Code, rec.Body.String())
		}
	}
	if rec := webPost(cookieA, "personal", `{"bag":[],"editions":[{"id":"ed-a","name":"A卷","ids":["q1"]}]}`); rec.Code != 204 {
		t.Fatal(rec.Code)
	}

	// Invalid paper_id -> 400.
	if rec := webGet(cookieA, "grading-pack/status?paper_id=bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid paper_id status should be 400, got %d", rec.Code)
	}

	// No pack yet -> exists=false, empty updatedAt, batchCount=0.
	recNone := webGet(cookieA, "grading-pack/status?paper_id=5E189D8EE1")
	if recNone.Code != http.StatusOK {
		t.Fatalf("status no pack failed: %d %s", recNone.Code, recNone.Body.String())
	}
	var st struct {
		Exists     bool   `json:"exists"`
		UpdatedAt  string `json:"updatedAt"`
		BatchCount int    `json:"batchCount"`
	}
	if err := json.Unmarshal(recNone.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Exists || st.UpdatedAt != "" || st.BatchCount != 0 {
		t.Fatalf("unexpected no-pack status: %+v", st)
	}

	// Sync pack -> exists=true with updatedAt.
	recSync := webPost(cookieA, "grading-pack", `{"editionId":"ed-a","pack":`+sampleGradingPackJSON("5E189D8EE1", "r1")+`}`)
	if recSync.Code != http.StatusOK {
		t.Fatalf("sync pack failed: %d %s", recSync.Code, recSync.Body.String())
	}
	recPack := webGet(cookieA, "grading-pack/status?paper_id=5E189D8EE1")
	if recPack.Code != http.StatusOK {
		t.Fatalf("status with pack failed: %d %s", recPack.Code, recPack.Body.String())
	}
	if err := json.Unmarshal(recPack.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Exists || st.UpdatedAt == "" || st.BatchCount != 0 {
		t.Fatalf("unexpected pack status: %+v", st)
	}
	// Another teacher cannot inspect it.
	if rec := webGet(cookieB, "grading-pack/status?paper_id=5E189D8EE1"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-teacher status should be 403, got %d %s", rec.Code, rec.Body.String())
	}

	// Push one batch -> batchCount=1.
	pushStats(`{"batch_id":"B-20261220-01","class_name":"高三1班","stats":[{"n":1,"total":40,"missed":8,"max":2,"mean":1.6,"lossRate":0.2}]}`)
	recStats := webGet(cookieA, "grading-pack/status?paper_id=5E189D8EE1")
	if recStats.Code != http.StatusOK {
		t.Fatalf("status with stats failed: %d %s", recStats.Code, recStats.Body.String())
	}
	if err := json.Unmarshal(recStats.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Exists || st.BatchCount != 1 || st.UpdatedAt == "" {
		t.Fatalf("unexpected stats status: %+v", st)
	}
	// No student PII fields in status response.
	if strings.Contains(recStats.Body.String(), "学生") || strings.Contains(recStats.Body.String(), "stude") || strings.Contains(recStats.Body.String(), "高三1班") {
		t.Fatalf("status leaked non-metadata: %s", recStats.Body.String())
	}
}

func TestGradingPackOverwriteProtection(t *testing.T) {
	const token = "bio-overwrite-token-xyz"
	t.Setenv("BIOLOGY_INTEGRATION_TOKEN", token)
	_, h, _ := setupGradingChannelTestApp(t, true)
	cookieA := loginTestCookie(t, h, "teacherA", "teacherA-pass-1")

	webPost := func(body string, extraHeaders map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/biology/library/grading-pack", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Biology-Library", "1")
		req.AddCookie(cookieA)
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	personalReq := httptest.NewRequest(http.MethodPost, "/biology/library/personal", strings.NewReader(`{"bag":[],"editions":[{"id":"ed-a","name":"A卷","ids":["q1"]}]}`))
	personalReq.Header.Set("Content-Type", "application/json")
	personalReq.Header.Set("X-Biology-Library", "1")
	personalReq.AddCookie(cookieA)
	personalRec := httptest.NewRecorder()
	h.ServeHTTP(personalRec, personalReq)
	if personalRec.Code != 204 {
		t.Fatalf("seed personal failed: %d %s", personalRec.Code, personalRec.Body.String())
	}

	packWithTime := func(note, generatedAt string) string {
		raw := sampleGradingPackJSON("5E189D8EE1", note)
		return `{"generated_at":"` + generatedAt + `",` + strings.TrimPrefix(raw, "{")
	}

	// First write -> 200.
	packA := packWithTime("答出叶绿体得2分", "2026-12-20T08:00:00+08:00")
	if rec := webPost(`{"editionId":"ed-a","pack":`+packA+`}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("first pack write failed: %d %s", rec.Code, rec.Body.String())
	}
	// Only generated_at changes -> substantive content is identical -> idempotent 200 without confirm.
	packB := packWithTime("答出叶绿体得2分", "2026-12-20T09:30:00+08:00")
	if rec := webPost(`{"editionId":"ed-a","pack":`+packB+`}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("generated_at-only change should be 200, got %d %s", rec.Code, rec.Body.String())
	}

	// Push one stats batch so batchCount is reported.
	statsReq := httptest.NewRequest(http.MethodPost, "/biology/api/v1/grading-stats/5E189D8EE1", strings.NewReader(`{"batch_id":"B-20261220-01","class_name":"高三1班","stats":[{"n":1,"total":40,"missed":8,"max":2,"mean":1.6,"lossRate":0.2}]}`))
	statsReq.Header.Set("Authorization", "Bearer "+token)
	statsReq.Header.Set("Content-Type", "application/json")
	statsRec := httptest.NewRecorder()
	h.ServeHTTP(statsRec, statsReq)
	if statsRec.Code != http.StatusOK {
		t.Fatalf("push stats failed: %d %s", statsRec.Code, statsRec.Body.String())
	}

	// Substantive change without confirmation -> 409 with code/batchCount/updatedAt.
	packC := packWithTime("更新细则：叶绿体或叶绿体基质均得2分", "2026-12-20T10:00:00+08:00")
	rec409 := webPost(`{"editionId":"ed-a","pack":`+packC+`}`, nil)
	if rec409.Code != http.StatusConflict {
		t.Fatalf("substantive overwrite should be 409, got %d %s", rec409.Code, rec409.Body.String())
	}
	var resp struct {
		Code       string `json:"code"`
		Error      string `json:"error"`
		UpdatedAt  string `json:"updatedAt"`
		BatchCount int    `json:"batchCount"`
	}
	if err := json.Unmarshal(rec409.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Code != "pack_exists" || resp.BatchCount != 1 || resp.UpdatedAt == "" ||
		resp.Error != "该试卷编号已有批改包或阅卷成绩，直接覆盖会影响已印出旧卷的阅卷口径" {
		t.Fatalf("unexpected 409 response: %+v", resp)
	}

	// Confirm via header -> 200.
	if rec := webPost(`{"editionId":"ed-a","pack":`+packC+`}`, map[string]string{"X-Confirm-Overwrite": "1"}); rec.Code != http.StatusOK {
		t.Fatalf("header-confirmed overwrite failed: %d %s", rec.Code, rec.Body.String())
	}

	// Another substantive change confirms via body flag -> 200.
	packD := packWithTime("再次修订：答对任意一项得1分", "2026-12-20T11:00:00+08:00")
	if rec := webPost(`{"editionId":"ed-a","confirmOverwrite":true,"pack":`+packD+`}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("body-confirmed overwrite failed: %d %s", rec.Code, rec.Body.String())
	}
}
