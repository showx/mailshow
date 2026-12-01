package api

import (
	"net/http"
	"sort"
	"strings"

	"mailshow/internal/dkimkey"
	"mailshow/internal/store"
)

func (s *Server) overview(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, _ map[string]string) {
	stats, err := s.store.Stats()
	if err != nil {
		s.fail(w, err)
		return
	}
	domains := make([]string, 0, len(s.keys))
	for domain := range s.keys {
		domains = append(domains, domain)
	}
	sort.Strings(domains)
	writeJSON(w, http.StatusOK, map[string]any{
		"stats":             stats,
		"hostname":          s.cfg.Hostname,
		"smtp_listen":       s.cfg.SMTPListen,
		"submission_listen": s.cfg.SubmissionListen,
		"relay":             s.cfg.RelayHost != "",
		"relay_host":        s.cfg.RelayHost,
		"dkim_domains":      domains,
		"dkim_selector":     s.selector,
		"outbound_per_hour": s.cfg.OutboundPerHour,
		"external_forward":  s.cfg.ExternalForward(),
	})
}

func (s *Server) dns(w http.ResponseWriter, r *http.Request, _ *store.Mailbox, _ map[string]string) {
	name := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("domain")))
	domain, err := s.store.GetDomainByName(name)
	if err != nil {
		s.fail(w, err)
		return
	}
	host := s.cfg.Hostname
	records := []map[string]string{
		{"type": "MX", "host": domain.Name, "value": "10 " + host},
		{"type": "A", "host": host, "value": "服务器的公网 IPv4"},
		{"type": "AAAA", "host": host, "value": "如果有 IPv6，填服务器的公网 IPv6"},
		{"type": "TXT", "host": domain.Name, "value": "v=spf1 mx a:" + host + " ~all"},
		{"type": "TXT", "host": "_dmarc." + domain.Name, "value": "v=DMARC1; p=none; rua=mailto:postmaster@" + domain.Name},
	}
	if key := s.keys[domain.Name]; key != nil {
		dnsName, value, err := dkimkey.TXTRecord(s.selector, domain.Name, key)
		if err == nil {
			records = append(records, map[string]string{"type": "TXT", "host": dnsName, "value": value})
		}
	} else {
		records = append(records, map[string]string{
			"type":  "TXT",
			"host":  s.selector + "._domainkey." + domain.Name,
			"value": "尚未配置 DKIM。生成密钥后把 dkim_keys 写入配置，再执行 mailshow dkim-dns",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"domain":   domain.Name,
		"hostname": host,
		"records":  records,
		"notes": []string{
			"MX 的主机名必须能被公网解析到这台服务器。",
			"防火墙放行 TCP 25（收信）和 587（发信提交）。网页端口放在反向代理后面即可。",
			"服务器商经常默认封禁出站 25 端口。如果无法直连对方 MX，就配置 relay_host 走中继。",
		},
	})
}

func (s *Server) listDomains(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, _ map[string]string) {
	items, err := s.store.ListDomains()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) createDomain(w http.ResponseWriter, r *http.Request, _ *store.Mailbox, _ map[string]string) {
	var req struct {
		Name string `json:"name"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	item, err := s.store.CreateDomain(req.Name)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) patchDomain(w http.ResponseWriter, r *http.Request, _ *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	var req struct {
		Active *bool `json:"active"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if req.Active == nil {
		writeErr(w, http.StatusBadRequest, "缺少 active")
		return
	}
	if err := s.store.SetDomainActive(id, *req.Active); err != nil {
		s.fail(w, err)
		return
	}
	item, err := s.store.GetDomain(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) deleteDomain(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteDomain(id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) listMailboxes(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, _ map[string]string) {
	items, err := s.store.ListMailboxes()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) createMailbox(w http.ResponseWriter, r *http.Request, _ *store.Mailbox, _ map[string]string) {
	var req struct {
		DomainID    int64  `json:"domain_id"`
		LocalPart   string `json:"local_part"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
		IsAdmin     bool   `json:"is_admin"`
		QuotaMB     int64  `json:"quota_mb"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	quota, err := mbToBytes(req.QuotaMB)
	if err != nil {
		s.fail(w, err)
		return
	}
	item, err := s.store.CreateMailbox(req.DomainID, req.LocalPart, req.DisplayName, req.Password, req.IsAdmin, quota)
	if err != nil {
		s.fail(w, err)
		return
	}
	item.PasswordHash = ""
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) patchMailbox(w http.ResponseWriter, r *http.Request, _ *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	var req struct {
		DisplayName *string `json:"display_name"`
		Password    *string `json:"password"`
		IsAdmin     *bool   `json:"is_admin"`
		Active      *bool   `json:"active"`
		QuotaMB     *int64  `json:"quota_mb"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	patch := store.MailboxPatch{
		DisplayName: req.DisplayName,
		Password:    req.Password,
		IsAdmin:     req.IsAdmin,
		Active:      req.Active,
	}
	if req.QuotaMB != nil {
		quota, err := mbToBytes(*req.QuotaMB)
		if err != nil {
			s.fail(w, err)
			return
		}
		patch.QuotaBytes = &quota
	}
	item, err := s.store.UpdateMailbox(id, patch)
	if err != nil {
		s.fail(w, err)
		return
	}
	item.PasswordHash = ""
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) deleteMailbox(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteMailbox(id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) mailboxAccess(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	ids, err := s.store.ListDelegatedMailboxIDs(id)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"mailbox_ids": ids})
}

func (s *Server) setMailboxAccess(w http.ResponseWriter, r *http.Request, _ *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	var req struct {
		MailboxIDs []int64 `json:"mailbox_ids"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if req.MailboxIDs == nil {
		writeErr(w, http.StatusBadRequest, "请提供授权邮箱列表")
		return
	}
	if err := s.store.ReplaceDelegatedMailboxes(id, req.MailboxIDs); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) listAliases(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, _ map[string]string) {
	items, err := s.store.ListAliases()
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) createAlias(w http.ResponseWriter, r *http.Request, _ *store.Mailbox, _ map[string]string) {
	var req struct {
		DomainID     int64    `json:"domain_id"`
		Source       string   `json:"source"`
		Destinations []string `json:"destinations"`
		SendAs       bool     `json:"send_as"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	item, err := s.store.CreateAliasWithSendAs(req.DomainID, req.Source, req.Destinations, req.SendAs)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) patchAlias(w http.ResponseWriter, r *http.Request, _ *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	var req struct {
		SendAs *bool `json:"send_as"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if req.SendAs == nil {
		writeErr(w, http.StatusBadRequest, "缺少 send_as")
		return
	}
	if err := s.store.SetAliasSendAs(id, *req.SendAs); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) deleteAlias(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteAlias(id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) queue(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, _ map[string]string) {
	items, err := s.store.ListQueue(100)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) deleteQueue(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteQueue(id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) retryQueue(w http.ResponseWriter, _ *http.Request, _ *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.RetryQueue(id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
