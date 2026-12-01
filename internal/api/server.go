package api

import (
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"mailshow/internal/auth"
	"mailshow/internal/config"
	"mailshow/internal/deliver"
	"mailshow/internal/store"
	"mailshow/internal/version"
)

type Server struct {
	cfg      *config.Config
	store    *store.Store
	deliver  *deliver.Service
	auth     *auth.Service
	keys     map[string]*rsa.PrivateKey
	selector string
	limiter  *loginLimiter
	routes   []route
}

type route struct {
	method string
	path   string
	auth   bool
	admin  bool
	fn     func(http.ResponseWriter, *http.Request, *store.Mailbox, map[string]string)
}

func New(cfg *config.Config, st *store.Store, del *deliver.Service, au *auth.Service, keys map[string]*rsa.PrivateKey) *Server {
	if keys == nil {
		keys = map[string]*rsa.PrivateKey{}
	}
	s := &Server{
		cfg:      cfg,
		store:    st,
		deliver:  del,
		auth:     au,
		keys:     keys,
		selector: cfg.DKIMSelector,
		limiter:  newLoginLimiter(),
	}
	s.routes = []route{
		{"GET", "/api/health", false, false, s.health},
		{"POST", "/api/login", false, false, s.login},
		{"GET", "/api/me", true, false, s.me},
		{"PATCH", "/api/me", true, false, s.updateMe},
		{"POST", "/api/me/password", true, false, s.changePassword},
		{"GET", "/api/folders", true, false, s.folders},
		{"GET", "/api/messages", true, false, s.listMessages},
		{"POST", "/api/messages/read-all", true, false, s.readAll},
		{"POST", "/api/messages/bulk", true, false, s.bulkMessages},
		{"GET", "/api/contacts", true, false, s.contacts},
		{"GET", "/api/preferences", true, false, s.getPrefs},
		{"PUT", "/api/preferences", true, false, s.savePrefs},
		{"POST", "/api/send", true, false, s.send},
		{"POST", "/api/drafts", true, false, s.saveDraft},
		{"PUT", "/api/drafts/{id}", true, false, s.saveDraft},
		{"POST", "/api/drafts/{id}/send", true, false, s.sendDraft},
		{"GET", "/api/messages/{id}", true, false, s.getMessage},
		{"POST", "/api/messages/{id}/read", true, false, s.setRead},
		{"GET", "/api/blocks", true, false, s.listBlocks},
		{"POST", "/api/blocks", true, false, s.addBlock},
		{"DELETE", "/api/blocks", true, false, s.deleteBlock},
		{"POST", "/api/messages/{id}/star", true, false, s.star},
		{"POST", "/api/messages/{id}/move", true, false, s.move},
		{"DELETE", "/api/messages/{id}", true, false, s.deleteMessage},
		{"GET", "/api/messages/{id}/raw", true, false, s.rawMessage},
		{"GET", "/api/messages/{id}/attachments/{index}", true, false, s.attachment},
		{"DELETE", "/api/trash", true, false, s.emptyTrash},
		{"GET", "/api/admin/overview", true, true, s.overview},
		{"GET", "/api/admin/dns", true, true, s.dns},
		{"GET", "/api/admin/domains", true, true, s.listDomains},
		{"POST", "/api/admin/domains", true, true, s.createDomain},
		{"PATCH", "/api/admin/domains/{id}", true, true, s.patchDomain},
		{"DELETE", "/api/admin/domains/{id}", true, true, s.deleteDomain},
		{"GET", "/api/admin/mailboxes", true, true, s.listMailboxes},
		{"POST", "/api/admin/mailboxes", true, true, s.createMailbox},
		{"PATCH", "/api/admin/mailboxes/{id}", true, true, s.patchMailbox},
		{"DELETE", "/api/admin/mailboxes/{id}", true, true, s.deleteMailbox},
		{"GET", "/api/admin/aliases", true, true, s.listAliases},
		{"POST", "/api/admin/aliases", true, true, s.createAlias},
		{"DELETE", "/api/admin/aliases/{id}", true, true, s.deleteAlias},
		{"GET", "/api/admin/queue", true, true, s.queue},
		{"POST", "/api/admin/queue/{id}/retry", true, true, s.retryQueue},
		{"DELETE", "/api/admin/queue/{id}", true, true, s.deleteQueue},
	}
	return s
}

func (s *Server) Handler() http.Handler {
	static := newStatic(s.cfg.WebDir)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; base-uri 'none'; form-action 'self'; frame-src 'self'")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			s.serveAPI(w, r)
			return
		}
		static.ServeHTTP(w, r)
	})
}

func (s *Server) serveAPI(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path != "/" && strings.HasSuffix(path, "/") {
		path = strings.TrimSuffix(path, "/")
	}
	for _, rt := range s.routes {
		if r.Method != rt.method {
			continue
		}
		params, ok := matchPath(rt.path, path)
		if !ok {
			continue
		}
		var user *store.Mailbox
		if rt.auth {
			mb, err := s.userFrom(r)
			if err != nil {
				writeErr(w, http.StatusUnauthorized, "登录已失效")
				return
			}
			if rt.admin && !mb.IsAdmin {
				writeErr(w, http.StatusForbidden, "需要管理员权限")
				return
			}
			user = mb
		}
		rt.fn(w, r, user, params)
		return
	}
	writeErr(w, http.StatusNotFound, "接口不存在")
}

func (s *Server) userFrom(r *http.Request) (*store.Mailbox, error) {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return nil, errors.New("missing")
	}
	claims, err := s.auth.Parse(strings.TrimPrefix(h, "Bearer "))
	if err != nil {
		return nil, err
	}
	id, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil {
		return nil, err
	}
	mb, err := s.store.GetMailbox(id)
	if err != nil || !mb.Active || mb.TokenVersion != claims.TV || !strings.EqualFold(mb.Email, claims.Email) {
		return nil, errors.New("invalid")
	}
	mb.PasswordHash = ""
	return mb, nil
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, _ map[string]string) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": version.Version})
}

type loginLimiter struct {
	mu sync.Mutex
	m  map[string][]time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{m: map[string][]time.Time{}}
}

func (l *loginLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cut := now.Add(-10 * time.Minute)
	old := l.m[key]
	kept := old[:0]
	for _, t := range old {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= 20 {
		l.m[key] = kept
		return false
	}
	l.m[key] = append(kept, now)
	return true
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	var se *deliver.SMTPError
	if errors.As(err, &se) {
		msg := se.Public
		if msg == "" {
			msg = "发信失败"
		}
		code := http.StatusBadRequest
		if se.Code == 452 {
			code = http.StatusInsufficientStorage
		}
		if se.Code == 552 {
			code = http.StatusRequestEntityTooLarge
		}
		writeErr(w, code, msg)
		return
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "内容不存在")
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, "已经存在")
	case errors.Is(err, store.ErrAuth):
		writeErr(w, http.StatusUnauthorized, "邮箱或密码错误")
	case errors.Is(err, store.ErrLastAdmin):
		writeErr(w, http.StatusBadRequest, err.Error())
	default:
		msg := err.Error()
		lower := strings.ToLower(msg)
		if strings.Contains(lower, "sql") || strings.Contains(lower, "sqlite") || strings.Contains(lower, "constraint") {
			slog.Error("接口失败", "err", err)
			writeErr(w, http.StatusInternalServerError, "服务器内部错误")
			return
		}
		writeErr(w, http.StatusBadRequest, msg)
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	return readJSONLimit(w, r, dst, 2<<20)
}

func (s *Server) readJSONLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	return readJSONLimit(w, r, dst, limit)
}

func readJSONLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	if limit <= 0 {
		limit = 2 << 20
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmtBadJSON(err)
	}
	return nil
}

func fmtBadJSON(err error) error {
	if errors.Is(err, io.EOF) {
		return errors.New("请求内容为空")
	}
	return errors.New("请求格式不正确")
}

func matchPath(pattern, path string) (map[string]string, bool) {
	pp := splitPath(pattern)
	aa := splitPath(path)
	if len(pp) != len(aa) {
		return nil, false
	}
	params := map[string]string{}
	for i := range pp {
		if strings.HasPrefix(pp[i], "{") && strings.HasSuffix(pp[i], "}") {
			params[pp[i][1:len(pp[i])-1]] = aa[i]
			continue
		}
		if pp[i] != aa[i] {
			return nil, false
		}
	}
	return params, true
}

func splitPath(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func paramID(p map[string]string, name string) (int64, error) {
	id, err := strconv.ParseInt(p[name], 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("参数不正确")
	}
	return id, nil
}

func userView(mb *store.Mailbox, used int64) map[string]any {
	return map[string]any{
		"id":           mb.ID,
		"email":        mb.Email,
		"display_name": mb.DisplayName,
		"is_admin":     mb.IsAdmin,
		"active":       mb.Active,
		"quota_bytes":  mb.QuotaBytes,
		"used_bytes":   used,
	}
}

func mbToBytes(mb int64) (int64, error) {
	if mb < 0 {
		return 0, errors.New("容量不正确")
	}
	if mb == 0 {
		return 0, nil
	}
	if mb > 102400 {
		return 0, errors.New("单个邮箱容量不能超过 100 GB")
	}
	return mb << 20, nil
}
