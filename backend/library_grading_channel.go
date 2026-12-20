package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxGradingPackBodyBytes  = 16 << 20 // 16 MiB
	maxGradingStatsBodyBytes = 1 << 20  // 1 MiB
	gradingPackSchemaVersion = "2.1"
)

type gradingPackBackup struct {
	PaperID       string          `json:"paperId"`
	Account       string          `json:"account"`
	EditionID     string          `json:"editionId"`
	SchemaVersion string          `json:"schemaVersion"`
	RawJSON       json.RawMessage `json:"rawJson"`
	UpdatedAt     string          `json:"updatedAt"`
}

type gradingStatsBackup struct {
	PaperID   string          `json:"paperId"`
	BatchID   string          `json:"batchId"`
	ClassName string          `json:"className,omitempty"`
	PushedAt  string          `json:"pushedAt"`
	StatsJSON json.RawMessage `json:"statsJson"`
	UpdatedAt string          `json:"updatedAt"`
}

type gradingBatchMeta struct {
	BatchID   string `json:"batchId"`
	ClassName string `json:"className"`
	PushedAt  string `json:"pushedAt"`
	UpdatedAt string `json:"updatedAt"`
}

type gradingStatItem struct {
	N        int      `json:"n"`
	Missed   int      `json:"missed"`
	Total    int      `json:"total"`
	LossRate *float64 `json:"lossRate,omitempty"`
	Max      *float64 `json:"max,omitempty"`
	Mean     *float64 `json:"mean,omitempty"`
}

type gradingStatsWebResponse struct {
	PaperID    string             `json:"paperId"`
	BatchCount int                `json:"batchCount"`
	Batches    []gradingBatchMeta `json:"batches"`
	Stats      []gradingStatItem  `json:"stats"`
}

type machineGradingStatsRequest struct {
	BatchID   string                   `json:"batch_id"`
	ClassName string                   `json:"class_name"`
	PushedAt  string                   `json:"pushed_at"`
	Stats     []machineGradingStatItem `json:"stats"`
}

type machineGradingStatItem struct {
	N        *int     `json:"n"`
	Total    *int     `json:"total"`
	Missed   *int     `json:"missed"`
	LossRate *float64 `json:"lossRate"`
	Max      *float64 `json:"max"`
	Mean     *float64 `json:"mean"`
}

type machineGradingStatsResponse struct {
	OK         bool              `json:"ok"`
	PaperID    string            `json:"paper_id"`
	BatchID    string            `json:"batch_id"`
	ClassName  string            `json:"class_name,omitempty"`
	BatchCount int               `json:"batch_count"`
	Stats      []gradingStatItem `json:"stats"`
}

func integrationToken() string {
	return strings.TrimSpace(os.Getenv("BIOLOGY_INTEGRATION_TOKEN"))
}

func verifyBearerToken(r *http.Request) bool {
	expected := integrationToken()
	if expected == "" {
		return false
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	const prefix = "Bearer "
	if len(auth) <= len(prefix) || !strings.EqualFold(auth[:len(prefix)], prefix) {
		return false
	}
	got := strings.TrimSpace(auth[len(prefix):])
	if got == "" {
		return false
	}
	gotSum := sha256.Sum256([]byte(got))
	expSum := sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(gotSum[:], expSum[:]) == 1 &&
		subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func isValidPaperID(s string) bool {
	if len(s) != 10 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func isValidBatchID(s string) bool {
	n := utf8.RuneCountInString(s)
	if n < 1 || n > 128 {
		return false
	}
	return strings.IndexFunc(s, unicode.IsControl) < 0
}

func isValidClassName(s string) bool {
	if s == "" {
		return true
	}
	if utf8.RuneCountInString(s) > 64 {
		return false
	}
	return strings.IndexFunc(s, unicode.IsControl) < 0
}

func isJSONContentType(ct string) bool {
	mediaType, _, err := mime.ParseMediaType(ct)
	return err == nil && strings.EqualFold(mediaType, "application/json")
}

func setGradingSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "same-origin")
}

func writeGradingJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeGradingJSONError(w http.ResponseWriter, status int, code, message string) {
	writeGradingJSON(w, status, map[string]string{
		"error":   code,
		"message": message,
	})
}

// matchMachineGradingRoute enforces the strict minimal route whitelist for
// Bearer-authenticated machine calls:
//   - GET  /api/v1/grading-packs/{paper_id}
//   - POST /api/v1/grading-stats/{paper_id}
func matchMachineGradingRoute(method, apiPath string) (route, paperID string, ok bool) {
	if method == http.MethodGet && strings.HasPrefix(apiPath, "/api/v1/grading-packs/") {
		rest := strings.TrimPrefix(apiPath, "/api/v1/grading-packs/")
		if rest != "" && !strings.Contains(rest, "/") && rest != "." && rest != ".." {
			return "grading-packs", rest, true
		}
		return "", "", false
	}
	if method == http.MethodPost && strings.HasPrefix(apiPath, "/api/v1/grading-stats/") {
		rest := strings.TrimPrefix(apiPath, "/api/v1/grading-stats/")
		if rest != "" && !strings.Contains(rest, "/") && rest != "." && rest != ".." {
			return "grading-stats", rest, true
		}
		return "", "", false
	}
	return "", "", false
}

func (l *libraryPage) serveGradingMachineAPI(w http.ResponseWriter, r *http.Request) {
	setGradingSecurityHeaders(w)
	if integrationToken() == "" {
		writeGradingJSONError(w, http.StatusServiceUnavailable, "integration_disabled", "外部批改通道未启用")
		return
	}
	route, paperID, ok := matchMachineGradingRoute(r.Method, r.URL.Path)
	if !ok {
		writeGradingJSONError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	if !verifyBearerToken(r) {
		writeGradingJSONError(w, http.StatusUnauthorized, "unauthorized", "无效或缺失 Bearer Token")
		return
	}
	switch route {
	case "grading-packs":
		l.handleMachineGetGradingPack(w, paperID)
	case "grading-stats":
		l.handleMachinePostGradingStats(w, r, paperID)
	default:
		writeGradingJSONError(w, http.StatusNotFound, "not_found", "接口不存在")
	}
}

func (l *libraryPage) handleMachineGetGradingPack(w http.ResponseWriter, paperID string) {
	if !isValidPaperID(paperID) {
		writeGradingJSONError(w, http.StatusBadRequest, "invalid_paper_id", "paper_id 须为 10 位大写十六进制")
		return
	}
	var raw string
	err := l.db.QueryRow("select raw_json from library_grading_packs where paper_id=?", paperID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		writeGradingJSON(w, http.StatusNotFound, map[string]string{
			"error":    "grading_pack_not_synced",
			"paper_id": paperID,
			"message":  "请在 biofolio 点击一次同步批改包或导出封版后再试",
		})
		return
	}
	if err != nil {
		writeGradingJSONError(w, http.StatusInternalServerError, "internal_error", "读取批改包失败")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, raw)
}

func (l *libraryPage) handleMachinePostGradingStats(w http.ResponseWriter, r *http.Request, paperID string) {
	if !isValidPaperID(paperID) {
		writeGradingJSONError(w, http.StatusBadRequest, "invalid_paper_id", "paper_id 须为 10 位大写十六进制")
		return
	}
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		writeGradingJSONError(w, http.StatusUnsupportedMediaType, "invalid_content_type", "Content-Type 须为 application/json")
		return
	}

	limited := http.MaxBytesReader(w, r.Body, maxGradingStatsBodyBytes)
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()

	var req machineGradingStatsRequest
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeGradingJSONError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "请求体超过大小限制")
			return
		}
		writeGradingJSONError(w, http.StatusBadRequest, "invalid_payload", "请求体格式无效或包含禁止字段")
		return
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		writeGradingJSONError(w, http.StatusBadRequest, "invalid_payload", "请求体包含多余数据")
		return
	}

	batchID := strings.TrimSpace(req.BatchID)
	if !isValidBatchID(batchID) {
		writeGradingJSONError(w, http.StatusBadRequest, "invalid_batch_id", "batch_id 须为 1 至 128 个非控制字符")
		return
	}

	className := strings.TrimSpace(req.ClassName)
	if !isValidClassName(className) {
		writeGradingJSONError(w, http.StatusBadRequest, "invalid_class_name", "class_name 须不超过 64 个非控制字符")
		return
	}

	nowUTC := time.Now().UTC().Format(time.RFC3339)
	pushedAt := strings.TrimSpace(req.PushedAt)
	if pushedAt == "" {
		pushedAt = nowUTC
	} else if _, err := time.Parse(time.RFC3339Nano, pushedAt); err != nil {
		writeGradingJSONError(w, http.StatusBadRequest, "invalid_pushed_at", "pushed_at 须为合法的 RFC3339 时间")
		return
	}

	if len(req.Stats) == 0 {
		writeGradingJSONError(w, http.StatusBadRequest, "invalid_stats", "stats 须为非空数组")
		return
	}

	seen := make(map[int]bool, len(req.Stats))
	cleanStats := make([]gradingStatItem, 0, len(req.Stats))
	for _, item := range req.Stats {
		if item.N == nil || *item.N <= 0 {
			writeGradingJSONError(w, http.StatusBadRequest, "invalid_stats", "题号 n 须为正整数")
			return
		}
		if seen[*item.N] {
			writeGradingJSONError(w, http.StatusBadRequest, "invalid_stats", "同批次存在重复题号")
			return
		}
		seen[*item.N] = true

		if item.Total == nil || *item.Total < 0 {
			writeGradingJSONError(w, http.StatusBadRequest, "invalid_stats", "total 须为非负整数")
			return
		}
		if item.Missed == nil || *item.Missed < 0 || *item.Missed > *item.Total {
			writeGradingJSONError(w, http.StatusBadRequest, "invalid_stats", "missed 须满足 0 <= missed <= total")
			return
		}
		if item.LossRate != nil {
			v := *item.LossRate
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
				writeGradingJSONError(w, http.StatusBadRequest, "invalid_stats", "lossRate 须位于 [0, 1]")
				return
			}
		}
		if item.Max != nil {
			v := *item.Max
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				writeGradingJSONError(w, http.StatusBadRequest, "invalid_stats", "max 须为非负数")
				return
			}
		}
		if item.Mean != nil {
			v := *item.Mean
			if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
				writeGradingJSONError(w, http.StatusBadRequest, "invalid_stats", "mean 须为非负数")
				return
			}
			if item.Max != nil && *item.Max > 0 && v > *item.Max {
				writeGradingJSONError(w, http.StatusBadRequest, "invalid_stats", "mean 不能大于 max")
				return
			}
		}

		entry := gradingStatItem{
			N:      *item.N,
			Total:  *item.Total,
			Missed: *item.Missed,
		}
		if item.LossRate != nil {
			v := *item.LossRate
			entry.LossRate = &v
		}
		if item.Max != nil {
			v := *item.Max
			entry.Max = &v
		}
		if item.Mean != nil {
			v := *item.Mean
			entry.Mean = &v
		}
		cleanStats = append(cleanStats, entry)
	}

	statsBytes, err := json.Marshal(cleanStats)
	if err != nil {
		writeGradingJSONError(w, http.StatusInternalServerError, "internal_error", "序列化汇总数据失败")
		return
	}

	_, err = l.db.Exec(`insert into library_grading_stats(paper_id,batch_id,class_name,pushed_at,stats_json,updated_at)
		values(?,?,?,?,?,?)
		on conflict(paper_id,batch_id) do update set
			class_name=excluded.class_name,
			pushed_at=excluded.pushed_at,
			stats_json=excluded.stats_json,
			updated_at=excluded.updated_at`,
		paperID, batchID, className, pushedAt, string(statsBytes), nowUTC)
	if err != nil {
		writeGradingJSONError(w, http.StatusInternalServerError, "internal_error", "保存阅卷汇总失败")
		return
	}

	batches, aggregated, err := l.aggregateGradingStats(paperID)
	if err != nil {
		writeGradingJSONError(w, http.StatusInternalServerError, "internal_error", "聚合全年级汇总失败")
		return
	}

	writeGradingJSON(w, http.StatusOK, machineGradingStatsResponse{
		OK:         true,
		PaperID:    paperID,
		BatchID:    batchID,
		ClassName:  className,
		BatchCount: len(batches),
		Stats:      aggregated,
	})
}

func (l *libraryPage) accountOwnsEdition(account, editionID string) (bool, error) {
	if editionID == "" {
		return false, nil
	}
	var body string
	err := l.db.QueryRow("select body from library_personal where account=?", account).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var personal struct {
		Editions []struct {
			ID string `json:"id"`
		} `json:"editions"`
	}
	if err := json.Unmarshal([]byte(body), &personal); err != nil {
		return false, err
	}
	for _, ed := range personal.Editions {
		if ed.ID == editionID {
			return true, nil
		}
	}
	return false, nil
}

func gradingPackSubstantiveEqual(a, b string) bool {
	strip := func(raw string) (string, bool) {
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return "", false
		}
		var clean func(any) any
		clean = func(node any) any {
			switch x := node.(type) {
			case map[string]any:
				for k, child := range x {
					switch k {
					case "generated_at", "generatedAt", "updated_at", "updatedAt":
						delete(x, k)
					default:
						x[k] = clean(child)
					}
				}
				return x
			case []any:
				for i := range x {
					x[i] = clean(x[i])
				}
				return x
			default:
				return node
			}
		}
		out, err := json.Marshal(clean(v))
		if err != nil {
			return "", false
		}
		return string(out), true
	}
	ca, oka := strip(a)
	cb, okb := strip(b)
	return oka && okb && ca == cb
}

func (l *libraryPage) countGradingStats(paperID string) (int, error) {
	var n int
	err := l.db.QueryRow("select count(*) from library_grading_stats where paper_id=?", paperID).Scan(&n)
	return n, err
}

func (l *libraryPage) handleWebGetGradingPackStatus(w http.ResponseWriter, r *http.Request, id string) {
	paperID := strings.TrimSpace(r.URL.Query().Get("paper_id"))
	if !isValidPaperID(paperID) {
		writeGradingJSONError(w, http.StatusBadRequest, "invalid_paper_id", "paper_id 须为 10 位大写十六进制")
		return
	}
	type statusResponse struct {
		Exists     bool   `json:"exists"`
		UpdatedAt  string `json:"updatedAt"`
		BatchCount int    `json:"batchCount"`
	}
	var owner, updatedAt string
	err := l.db.QueryRow("select account, updated_at from library_grading_packs where paper_id=?", paperID).Scan(&owner, &updatedAt)
	exists := true
	if errors.Is(err, sql.ErrNoRows) {
		exists = false
	} else if err != nil {
		writeGradingJSONError(w, http.StatusInternalServerError, "internal_error", "读取批改包状态失败")
		return
	} else if id != "" && owner != id {
		writeGradingJSONError(w, http.StatusForbidden, "forbidden", "无权查看其他教师的批改包状态")
		return
	}
	batchCount := 0
	if exists || id == "" {
		n, err := l.countGradingStats(paperID)
		if err != nil {
			writeGradingJSONError(w, http.StatusInternalServerError, "internal_error", "读取阅卷批次失败")
			return
		}
		batchCount = n
	}
	writeGradingJSON(w, http.StatusOK, statusResponse{
		Exists:     exists,
		UpdatedAt:  updatedAt,
		BatchCount: batchCount,
	})
}

func (l *libraryPage) handleWebPostGradingPack(w http.ResponseWriter, r *http.Request, id string) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxGradingPackBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "批改包体积过大（上限 16 MiB）", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "请求读取失败", http.StatusBadRequest)
		return
	}
	if !json.Valid(body) {
		http.Error(w, "批改包数据格式无效", http.StatusBadRequest)
		return
	}

	var req struct {
		EditionID        string          `json:"editionId"`
		Pack             json.RawMessage `json:"pack"`
		ConfirmOverwrite bool            `json:"confirmOverwrite"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "批改包请求格式无效", http.StatusBadRequest)
		return
	}
	editionID := strings.TrimSpace(req.EditionID)
	if editionID == "" {
		http.Error(w, "缺少 editionId", http.StatusBadRequest)
		return
	}

	owned, err := l.accountOwnsEdition(id, editionID)
	if err != nil {
		http.Error(w, "校验试卷归属失败", http.StatusInternalServerError)
		return
	}
	if !owned {
		http.Error(w, "无权同步该试卷批改包（未在当前账号的已组试卷中找到）", http.StatusForbidden)
		return
	}

	packRaw := bytes.TrimSpace(req.Pack)
	if len(packRaw) == 0 || packRaw[0] != '{' || !json.Valid(packRaw) {
		http.Error(w, "批改包内容无效", http.StatusBadRequest)
		return
	}

	var meta struct {
		SchemaVersion string `json:"schemaVersion"`
		Paper         struct {
			PaperID string `json:"paper_id"`
		} `json:"paper"`
		Questions []json.RawMessage `json:"questions"`
	}
	if err := json.Unmarshal(packRaw, &meta); err != nil {
		http.Error(w, "批改包结构解析失败", http.StatusBadRequest)
		return
	}
	if meta.SchemaVersion != gradingPackSchemaVersion {
		http.Error(w, "仅支持 schemaVersion 2.1 批改包", http.StatusBadRequest)
		return
	}
	paperID := meta.Paper.PaperID
	if !isValidPaperID(paperID) {
		http.Error(w, "批改包 paper.paper_id 格式无效（须为 10 位大写十六进制）", http.StatusBadRequest)
		return
	}
	if len(meta.Questions) == 0 {
		http.Error(w, "批改包 questions 不能为空", http.StatusBadRequest)
		return
	}

	tx, err := l.db.Begin()
	if err != nil {
		http.Error(w, "保存批改包失败", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()

	confirmOverwrite := req.ConfirmOverwrite ||
		strings.TrimSpace(r.Header.Get("X-Confirm-Overwrite")) == "1" ||
		strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Confirm-Overwrite")), "true")

	var existingAccount, existingRaw, existingUpdatedAt string
	existing := true
	err = tx.QueryRow("select account, raw_json, updated_at from library_grading_packs where paper_id=?", paperID).Scan(&existingAccount, &existingRaw, &existingUpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		existing = false
	} else if err != nil {
		http.Error(w, "校验批改包归属失败", http.StatusInternalServerError)
		return
	}
	if existing && existingAccount != id && id != "" {
		http.Error(w, "该试卷批改包归属其他教师，无权覆盖", http.StatusForbidden)
		return
	}
	if existing && !gradingPackSubstantiveEqual(existingRaw, string(packRaw)) && !confirmOverwrite {
		var batchCount int
		if err := tx.QueryRow("select count(*) from library_grading_stats where paper_id=?", paperID).Scan(&batchCount); err != nil {
			http.Error(w, "校验已印旧卷批改包失败", http.StatusInternalServerError)
			return
		}
		setGradingSecurityHeaders(w)
		writeGradingJSON(w, http.StatusConflict, map[string]any{
			"code":       "pack_exists",
			"error":      "该试卷编号已有批改包或阅卷成绩，直接覆盖会影响已印出旧卷的阅卷口径",
			"updatedAt":  existingUpdatedAt,
			"batchCount": batchCount,
		})
		return
	}

	updatedAt := time.Now().UTC().Format(time.RFC3339)
	_, err = tx.Exec(`insert into library_grading_packs(paper_id,account,edition_id,schema_version,raw_json,updated_at)
		values(?,?,?,?,?,?)
		on conflict(paper_id) do update set
			account=excluded.account,
			edition_id=excluded.edition_id,
			schema_version=excluded.schema_version,
			raw_json=excluded.raw_json,
			updated_at=excluded.updated_at`,
		paperID, id, editionID, meta.SchemaVersion, string(packRaw), updatedAt)
	if err != nil || tx.Commit() != nil {
		http.Error(w, "保存批改包失败", http.StatusInternalServerError)
		return
	}

	jsonResponse(w, map[string]any{
		"ok":        true,
		"paperId":   paperID,
		"updatedAt": updatedAt,
	})
}

func (l *libraryPage) handleWebGetGradingStats(w http.ResponseWriter, r *http.Request, id string) {
	paperID := strings.TrimSpace(r.URL.Query().Get("paperId"))
	if !isValidPaperID(paperID) {
		http.Error(w, "paperId 格式无效", http.StatusBadRequest)
		return
	}

	if id != "" {
		var ownerAccount string
		err := l.db.QueryRow("select account from library_grading_packs where paper_id=?", paperID).Scan(&ownerAccount)
		if errors.Is(err, sql.ErrNoRows) {
			jsonResponse(w, gradingStatsWebResponse{
				PaperID:    paperID,
				BatchCount: 0,
				Batches:    []gradingBatchMeta{},
				Stats:      []gradingStatItem{},
			})
			return
		}
		if err != nil {
			http.Error(w, "校验试卷权限失败", http.StatusInternalServerError)
			return
		}
		if ownerAccount != id {
			http.Error(w, "无权查看其他教师的阅卷汇总", http.StatusForbidden)
			return
		}
	}

	batches, stats, err := l.aggregateGradingStats(paperID)
	if err != nil {
		http.Error(w, "读取阅卷汇总失败", http.StatusInternalServerError)
		return
	}

	jsonResponse(w, gradingStatsWebResponse{
		PaperID:    paperID,
		BatchCount: len(batches),
		Batches:    batches,
		Stats:      stats,
	})
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func round4(v float64) float64 {
	r := math.Round(v*10000) / 10000
	if r == 0 {
		return 0
	}
	return r
}

func ensureGradingStatsClassNameColumn(db *sql.DB) error {
	rows, err := db.Query("pragma table_info(library_grading_stats)")
	if err != nil {
		return err
	}
	hasClassName := false
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		if name == "class_name" {
			hasClassName = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if hasClassName {
		return nil
	}
	_, err = db.Exec("alter table library_grading_stats add column class_name text not null default ''")
	return err
}

func (l *libraryPage) aggregateGradingStats(paperID string) ([]gradingBatchMeta, []gradingStatItem, error) {
	rows, err := l.db.Query(`select batch_id, class_name, pushed_at, stats_json, updated_at
		from library_grading_stats
		where paper_id=?
		order by pushed_at asc, batch_id asc`, paperID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	batches := []gradingBatchMeta{}
	byQ := map[int][]gradingStatItem{}

	for rows.Next() {
		var meta gradingBatchMeta
		var statsJSON string
		if err := rows.Scan(&meta.BatchID, &meta.ClassName, &meta.PushedAt, &statsJSON, &meta.UpdatedAt); err != nil {
			return nil, nil, err
		}
		batches = append(batches, meta)

		var items []gradingStatItem
		if err := json.Unmarshal([]byte(statsJSON), &items); err != nil {
			return nil, nil, err
		}
		for _, item := range items {
			byQ[item.N] = append(byQ[item.N], item)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	if len(byQ) == 0 {
		return batches, []gradingStatItem{}, nil
	}

	qNums := make([]int, 0, len(byQ))
	for n := range byQ {
		qNums = append(qNums, n)
	}
	sort.Ints(qNums)

	out := make([]gradingStatItem, 0, len(qNums))
	for _, n := range qNums {
		entries := byQ[n]
		total := 0
		missed := 0
		var knownMax float64
		hasAnyMean := false
		for _, e := range entries {
			total += e.Total
			missed += e.Missed
			if e.Max != nil && *e.Max > 0 {
				knownMax = *e.Max
			}
			if e.Total > 0 && e.Mean != nil {
				hasAnyMean = true
			}
		}

		// Tier 1: weighted mean & lossRate when max > 0 and mean (or lossRate alongside mean) is present.
		allHaveScore := knownMax > 0 && hasAnyMean
		totalScore := 0.0
		totalMaxScore := 0.0
		if allHaveScore {
			for _, e := range entries {
				if e.Total <= 0 {
					continue
				}
				bMax := knownMax
				if e.Max != nil && *e.Max > 0 {
					bMax = *e.Max
				}
				var bMean float64
				switch {
				case e.Mean != nil:
					bMean = *e.Mean
				case e.LossRate != nil:
					bMean = (1.0 - clamp01(*e.LossRate)) * bMax
				default:
					allHaveScore = false
				}
				if !allHaveScore {
					break
				}
				totalScore += float64(e.Total) * bMean
				totalMaxScore += float64(e.Total) * bMax
			}
		}

		// Tier 2: weighted lossRate when mean is absent but every positive-total batch provides lossRate.
		allHaveLossRate := total > 0
		weightedLossSum := 0.0
		if allHaveLossRate {
			for _, e := range entries {
				if e.Total <= 0 {
					continue
				}
				if e.LossRate == nil {
					allHaveLossRate = false
					break
				}
				weightedLossSum += clamp01(*e.LossRate) * float64(e.Total)
			}
		}

		agg := gradingStatItem{
			N:      n,
			Missed: missed,
			Total:  total,
		}
		if knownMax > 0 {
			m := knownMax
			agg.Max = &m
		}
		if total > 0 {
			switch {
			case allHaveScore && totalMaxScore > 0:
				meanVal := round4(totalScore / float64(total))
				lossVal := round4(clamp01(1.0 - totalScore/totalMaxScore))
				agg.Mean = &meanVal
				agg.LossRate = &lossVal
			case allHaveLossRate:
				lossVal := round4(clamp01(weightedLossSum / float64(total)))
				agg.LossRate = &lossVal
			default:
				lossVal := round4(clamp01(float64(missed) / float64(total)))
				agg.LossRate = &lossVal
			}
		}
		out = append(out, agg)
	}
	return batches, out, nil
}
