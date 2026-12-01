package api

import (
	"context"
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

type accessLevel int

const (
	publicRoute accessLevel = iota
	accountRoute
	mailboxRoute
	adminRoute
)

type route struct {
	method string
	path   string
	access accessLevel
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
		{"GET", "/api/health", publicRoute, s.health},
		{"POST", "/api/login", publicRoute, s.login},
		{"GET", "/api/me", accountRoute, s.me},
		{"PATCH", "/api/me", accountRoute, s.updateMe},
		{"POST", "/api/me/password", accountRoute, s.changePassword},
		{"GET", "/api/mailboxes", accountRoute, s.accessibleMailboxes},
		{"GET", "/api/senders", mailboxRoute, s.senders},
		{"GET", "/api/folders", mailboxRoute, s.folders},
		{"GET", "/api/messages", mailboxRoute, s.listMessages},
		{"POST", "/api/messages/read-all", mailboxRoute, s.readAll},
		{"POST", "/api/messages/bulk", mailboxRoute, s.bulkMessages},
		{"GET", "/api/contacts", mailboxRoute, s.contacts},
		{"GET", "/api/preferences", mailboxRoute, s.getPrefs},
		{"PUT", "/api/preferences", accountRoute, s.savePrefs},
		{"POST", "/api/send", mailboxRoute, s.send},
		{"POST", "/api/drafts", mailboxRoute, s.saveDraft},
		{"PUT", "/api/drafts/{id}", mailboxRoute, s.saveDraft},
		{"POST", "/api/drafts/{id}/send", mailboxRoute, s.sendDraft},
		{"GET", "/api/messages/{id}", mailboxRoute, s.getMessage},
		{"POST", "/api/messages/{id}/read", mailboxRoute, s.setRead},
		{"GET", "/api/blocks", accountRoute, s.listBlocks},
		{"POST", "/api/blocks", accountRoute, s.addBlock},
		{"DELETE", "/api/blocks", accountRoute, s.deleteBlock},
		{"POST", "/api/messages/{id}/star", mailboxRoute, s.star},
		{"POST", "/api/messages/{id}/move", mailboxRoute, s.move},
		{"DELETE", "/api/messages/{id}", mailboxRoute, s.deleteMessage},
		{"GET", "/api/messages/{id}/raw", mailboxRoute, s.rawMessage},
		{"GET", "/api/messages/{id}/attachments/{index}", mailboxRoute, s.attachment},
		{"DELETE", "/api/trash", mailboxRoute, s.emptyTrash},
		{"GET", "/api/admin/overview", adminRoute, s.overview},
		{"GET", "/api/admin/dns", adminRoute, s.dns},
		{"GET", "/api/admin/domains", adminRoute, s.listDomains},
		{"POST", "/api/admin/domains", adminRoute, s.createDomain},
		{"PATCH", "/api/admin/domains/{id}", adminRoute, s.patchDomain},
		{"DELETE", "/api/admin/domains/{id}", adminRoute, s.deleteDomain},
		{"GET", "/api/admin/mailboxes", adminRoute, s.listMailboxes},
		{"POST", "/api/admin/mailboxes", adminRoute, s.createMailbox},
		{"PATCH", "/api/admin/mailboxes/{id}", adminRoute, s.patchMailbox},
		{"DELETE", "/api/admin/mailboxes/{id}", adminRoute, s.deleteMailbox},
		{"GET", "/api/admin/mailboxes/{id}/access", adminRoute, s.mailboxAccess},
		{"PUT", "/api/admin/mailboxes/{id}/access", adminRoute, s.setMailboxAccess},
		{"PATCH", "/api/admin/aliases/{id}", adminRoute, s.patchAlias},
		{"GET", "/api/admin/aliases", adminRoute, s.listAliases},
		{"POST", "/api/admin/aliases", adminRoute, s.createAlias},
		{"DELETE", "/api/admin/aliases/{id}", adminRoute, s.deleteAlias},
		{"GET", "/api/admin/queue", adminRoute, s.queue},
		{"POST", "/api/admin/queue/{id}/retry", adminRoute, s.retryQueue},
		{"DELETE", "/api/admin/queue/{id}", adminRoute, s.deleteQueue},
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
			w.Header().Set("Cache-Control", "no-store")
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
		if rt.access != publicRoute {
			mb, err := s.userFrom(r)
			if err != nil {
				writeErr(w, http.StatusUnauthorized, "登录已失效")
				return
			}
			if rt.access == adminRoute && !mb.IsAdmin {
				writeErr(w, http.StatusForbidden, "需要管理员权限")
				return
			}
			user = mb
			if selected := r.Header.Get("X-Mailbox-ID"); selected != "" {
				id, err := strconv.ParseInt(selected, 10, 64)
				if err != nil || id <= 0 {
					writeErr(w, http.StatusBadRequest, "邮箱编号无效")
					return
				}
				if id != mb.ID {
					if rt.access != mailboxRoute {
						writeErr(w, http.StatusForbidden, "此操作仅适用于登录账号")
						return
					}
					user, err = s.store.GetDelegatedMailbox(mb.ID, id)
					if errors.Is(err, store.ErrNotFound) {
						writeErr(w, http.StatusForbidden, "当前账号没有此邮箱的授权")
						return
					}
					if err != nil {
						s.fail(w, err)
						return
					}
					r = r.WithContext(context.WithValue(r.Context(), actorKey{}, mb))
				}
			}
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

func (s *Server) health(w http.ResponseWriter, r *http.Request, _ *store.Mailbox, _ map[string]string) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ready(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "version": version.Version})
		return
	}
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

func clientIP(r *http.Request, trustLoopbackProxy bool) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	if trustLoopbackProxy && net.ParseIP(host).IsLoopback() {
		if forwarded := net.ParseIP(r.Header.Get("X-Real-IP")); forwarded != nil {
			return forwarded.String()
		}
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
		if se.Code == 550 && strings.HasPrefix(se.Msg, "5.7.1 ") {
			code = http.StatusForbidden
		}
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
	case errors.Is(err, store.ErrOverQuota):
		writeErr(w, http.StatusInsufficientStorage, err.Error())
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
