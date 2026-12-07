package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

func (s *Server) registerProAccountBackups(m *http.ServeMux) {
	m.HandleFunc("GET /api/pro-account-backups", s.listProAccountBackups)
	m.HandleFunc("POST /api/pro-account-backups/{id}/details", s.proAccountBackupDetails)
	m.HandleFunc("GET /api/pro-account-backups/cleanup-preview", s.proAccountCleanupPreview)
	m.HandleFunc("POST /api/pro-account-backups/cleanup", s.cleanProAccountHistory)
}
func (s *Server) listProAccountBackups(w http.ResponseWriter, r *http.Request) {
	page, size := 1, 10
	for k, target := range map[string]*int{"page": &page, "page_size": &size} {
		if v := r.URL.Query().Get(k); v != "" {
			n, e := strconv.Atoi(v)
			if e != nil || n < 1 || n > 1000000 {
				writeAPI(w, 400, nil, "分页参数无效")
				return
			}
			*target = n
		}
	}
	if size > 500 {
		writeAPI(w, 400, nil, "每页最多500条")
		return
	}
	reader, e := s.store.ProListReader(r.Context())
	if e != nil {
		writeAPI(w, 500, nil, "读取备份失败")
		return
	}
	defer reader.Close()
	rows, total, e := reader.ProAccountBackups(r.Context(), strings.TrimSpace(r.URL.Query().Get("query")), page, size)
	if e != nil {
		writeAPI(w, 500, nil, "读取备份失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeAPI(w, 200, map[string]any{"items": rows, "total": total, "page": page, "page_size": size}, "")
}
func (s *Server) proAccountBackupDetails(w http.ResponseWriter, r *http.Request) {
	data, e := s.store.ProAccountBackupDetails(r.PathValue("id"))
	if errors.Is(e, sql.ErrNoRows) {
		writeAPI(w, 404, nil, "备份不存在")
		return
	}
	if e != nil {
		writeAPI(w, 500, nil, "备份读取或校验失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeAPI(w, 200, data, "")
}
func (s *Server) proAccountCleanupPreview(w http.ResponseWriter, r *http.Request) {
	reader, e := s.store.ProListReader(r.Context())
	if e != nil {
		writeAPI(w, 500, nil, "读取清理范围失败")
		return
	}
	defer reader.Close()
	plan, e := reader.ProAccountCleanupPreview()
	if e != nil {
		writeAPI(w, 500, nil, "读取清理范围失败")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeAPI(w, 200, plan, "")
}
func (s *Server) cleanProAccountHistory(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Version   string `json:"version"`
		RequestID string `json:"request_id"`
	}
	if decodeJSON(w, r, &in, 4096) != nil {
		return
	}
	// Never wait behind active issuance or hold an account while another worker
	// owns it. The transaction revalidates the preview and all durable guards.
	if !s.proRestock.tick.TryLock() {
		writeAPI(w, 409, nil, "补货正在核验，请稍后重试")
		return
	}
	defer s.proRestock.tick.Unlock()
	if !s.ejh.mu.TryLock() {
		writeAPI(w, 409, nil, "卡片正在操作，请稍后重试")
		return
	}
	defer s.ejh.mu.Unlock()
	if !s.proAutoMu.TryLock() {
		writeAPI(w, 409, nil, "账号正在启动，请稍后重试")
		return
	}
	defer s.proAutoMu.Unlock()
	plan, e := s.store.ProAccountCleanupPreview()
	if e != nil {
		writeAPI(w, 500, nil, "核验清理范围失败")
		return
	}
	locks := []*sync.Mutex{}
	defer func() {
		for _, l := range locks {
			l.Unlock()
		}
	}()
	for _, email := range plan.DeleteEmails {
		if s.proAutoJobs[email] != nil || s.proLoginAlreadyRunning(email) {
			writeAPI(w, 409, nil, "待清理账号正在执行，请重新预览")
			return
		}
		v, _ := s.proLocks.LoadOrStore("account:"+email, &sync.Mutex{})
		l := v.(*sync.Mutex)
		if !l.TryLock() {
			writeAPI(w, 409, nil, "待清理账号正在执行，请重新预览")
			return
		}
		locks = append(locks, l)
	}
	result, e := s.store.CleanProAccounts(in.RequestID, in.Version)
	if e != nil {
		writeAPI(w, 409, nil, e.Error())
		return
	}
	writeAPI(w, 200, result, "")
}
