package api

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"mailshow/internal/deliver"
	"mailshow/internal/mailutil"
	"mailshow/internal/store"
)

type addressBody struct {
	To         []string `json:"to"`
	Cc         []string `json:"cc"`
	Bcc        []string `json:"bcc"`
	Subject    string   `json:"subject"`
	Text       string   `json:"text"`
	InReplyTo  string   `json:"in_reply_to"`
	References string   `json:"references"`
	DraftID    int64    `json:"draft_id"`
}

func (s *Server) login(w http.ResponseWriter, r *http.Request, _ *store.Mailbox, _ map[string]string) {
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	key := clientIP(r) + "|" + strings.ToLower(strings.TrimSpace(req.Email))
	if !s.limiter.allow(key) {
		writeErr(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
		return
	}
	mb, err := s.store.Authenticate(req.Email, req.Password)
	if err != nil {
		s.fail(w, err)
		return
	}
	token, err := s.auth.Sign(mb)
	if err != nil {
		s.fail(w, err)
		return
	}
	used, _ := s.store.Usage(mb.ID)
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "user": userView(mb, used)})
}

func (s *Server) me(w http.ResponseWriter, _ *http.Request, u *store.Mailbox, _ map[string]string) {
	used, _ := s.store.Usage(u.ID)
	writeJSON(w, http.StatusOK, userView(u, used))
}

func (s *Server) updateMe(w http.ResponseWriter, r *http.Request, u *store.Mailbox, _ map[string]string) {
	var req struct {
		DisplayName string `json:"display_name"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	name := strings.TrimSpace(req.DisplayName)
	mb, err := s.store.UpdateMailbox(u.ID, store.MailboxPatch{DisplayName: &name})
	if err != nil {
		s.fail(w, err)
		return
	}
	used, _ := s.store.Usage(mb.ID)
	writeJSON(w, http.StatusOK, userView(mb, used))
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request, u *store.Mailbox, _ map[string]string) {
	var req struct {
		Current string `json:"current"`
		Next    string `json:"next"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if _, err := s.store.Authenticate(u.Email, req.Current); err != nil {
		writeErr(w, http.StatusBadRequest, "当前密码不正确")
		return
	}
	if len(req.Next) < 8 {
		writeErr(w, http.StatusBadRequest, "新密码至少 8 位")
		return
	}
	mb, err := s.store.UpdateMailbox(u.ID, store.MailboxPatch{Password: &req.Next})
	if err != nil {
		s.fail(w, err)
		return
	}
	token, err := s.auth.Sign(mb)
	if err != nil {
		s.fail(w, err)
		return
	}
	used, _ := s.store.Usage(mb.ID)
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "user": userView(mb, used)})
}

func (s *Server) folders(w http.ResponseWriter, _ *http.Request, u *store.Mailbox, _ map[string]string) {
	stats, starred, err := s.store.FolderStats(u.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	order := []string{"inbox", "starred", "sent", "drafts", "spam", "trash"}
	out := make([]map[string]any, 0, len(order))
	for _, id := range order {
		if id == "starred" {
			out = append(out, map[string]any{"id": id, "total": starred.Total, "unread": starred.Unread})
			continue
		}
		item := stats[id]
		out = append(out, map[string]any{"id": id, "total": item.Total, "unread": item.Unread})
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": out})
}

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request, u *store.Mailbox, _ map[string]string) {
	q := r.URL.Query()
	offset, _ := strconv.Atoi(q.Get("offset"))
	items, hasMore, err := s.store.ListMessages(u.ID, q.Get("folder"), q.Get("starred") == "1", q.Get("q"), 50, offset)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "has_more": hasMore})
}

func (s *Server) getMessage(w http.ResponseWriter, _ *http.Request, u *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	msg, err := s.store.GetMessage(u.ID, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if (msg.Folder == "inbox" || msg.Folder == "spam") && !msg.IsRead {
		_ = s.store.MarkRead(u.ID, id, true)
		msg.IsRead = true
	}
	writeJSON(w, http.StatusOK, msg)
}

func (s *Server) readAll(w http.ResponseWriter, r *http.Request, u *store.Mailbox, _ map[string]string) {
	var req struct {
		Folder string `json:"folder"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.MarkAllRead(u.ID, req.Folder); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) star(w http.ResponseWriter, r *http.Request, u *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	var req struct {
		Starred bool `json:"starred"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.SetStar(u.ID, id, req.Starred); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) move(w http.ResponseWriter, r *http.Request, u *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	var req struct {
		Folder string `json:"folder"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.MoveMessage(u.ID, id, req.Folder); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) deleteMessage(w http.ResponseWriter, _ *http.Request, u *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteMessage(u.ID, id); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) emptyTrash(w http.ResponseWriter, _ *http.Request, u *store.Mailbox, _ map[string]string) {
	if err := s.store.EmptyTrash(u.ID); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) send(w http.ResponseWriter, r *http.Request, u *store.Mailbox, _ map[string]string) {
	var req addressBody
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.deliverMail(u, req); err != nil {
		s.fail(w, err)
		return
	}
	if req.DraftID > 0 {
		_ = s.store.DiscardDraft(u.ID, req.DraftID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) sendDraft(w http.ResponseWriter, _ *http.Request, u *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	msg, err := s.store.GetMessage(u.ID, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if msg.Folder != "drafts" {
		writeErr(w, http.StatusBadRequest, "这不是草稿")
		return
	}
	req := addressBody{
		To:      splitAddrs(msg.ToAddrs),
		Cc:      splitAddrs(msg.CcAddrs),
		Bcc:     splitAddrs(msg.BccAddrs),
		Subject: msg.Subject,
		Text:    msg.BodyText,
	}
	if err := s.deliverMail(u, req); err != nil {
		s.fail(w, err)
		return
	}
	_ = s.store.DiscardDraft(u.ID, id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) saveDraft(w http.ResponseWriter, r *http.Request, u *store.Mailbox, p map[string]string) {
	var req addressBody
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if len(req.Text) > 1_000_000 {
		writeErr(w, http.StatusBadRequest, "草稿正文过长")
		return
	}
	var id int64
	if raw, ok := p["id"]; ok {
		parsed, err := paramID(map[string]string{"id": raw}, "id")
		if err != nil {
			s.fail(w, err)
			return
		}
		id = parsed
	}
	to, cc, bcc, err := cleanOptional(req)
	if err != nil {
		s.fail(w, err)
		return
	}
	newID, err := s.store.SaveDraft(u.ID, id, store.NewMessage{
		FromAddr: u.Email,
		FromName: u.DisplayName,
		ToAddrs:  mailutil.Join(to),
		CcAddrs:  mailutil.Join(cc),
		BccAddrs: mailutil.Join(bcc),
		Subject:  oneSubject(req.Subject),
		Text:     req.Text,
		Size:     int64(len(req.Text)),
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": newID})
}

func (s *Server) deliverMail(u *store.Mailbox, req addressBody) error {
	if len(req.Text) > 1_000_000 || len(req.Subject) > 998 {
		return errString("邮件内容过长")
	}
	to, cc, bcc, err := cleanOptional(req)
	if err != nil {
		return err
	}
	raw, err := mailutil.Build(s.cfg.Hostname, mailutil.Compose{
		FromName:   u.DisplayName,
		FromAddr:   u.Email,
		To:         to,
		Cc:         cc,
		Bcc:        bcc,
		Subject:    req.Subject,
		Text:       req.Text,
		InReplyTo:  req.InReplyTo,
		References: req.References,
	})
	if err != nil {
		return err
	}
	rcpts, err := mailutil.Recipients(to, cc, bcc)
	if err != nil {
		return err
	}
	return s.deliver.Accept(deliver.Input{
		Submission: true,
		User:       u,
		MailFrom:   u.Email,
		Recipients: rcpts,
		Raw:        raw,
	})
}

func (s *Server) rawMessage(w http.ResponseWriter, r *http.Request, u *store.Mailbox, p map[string]string) {
	msg, raw, err := s.ownedRaw(u, p)
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "message/rfc822")
	w.Header().Set("Content-Disposition", "attachment; filename=\"message.eml\"")
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, "message.eml", msg.CreatedAt, strings.NewReader(string(raw)))
}

func (s *Server) attachment(w http.ResponseWriter, r *http.Request, u *store.Mailbox, p map[string]string) {
	_, raw, err := s.ownedRaw(u, p)
	if err != nil {
		s.fail(w, err)
		return
	}
	index, err := strconv.Atoi(p["index"])
	if err != nil || index < 0 {
		writeErr(w, http.StatusBadRequest, "附件不存在")
		return
	}
	meta, data, err := mailutil.ExtractAttachment(raw, index)
	if err != nil {
		writeErr(w, http.StatusNotFound, "附件不存在")
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", contentDisposition(meta.Filename))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, meta.Filename, time.Now(), strings.NewReader(string(data)))
}

func (s *Server) ownedRaw(u *store.Mailbox, p map[string]string) (*store.Message, []byte, error) {
	id, err := paramID(p, "id")
	if err != nil {
		return nil, nil, err
	}
	msg, err := s.store.GetMessage(u.ID, id)
	if err != nil {
		return nil, nil, err
	}
	if msg.RawPath == "" {
		return nil, nil, store.ErrNotFound
	}
	raw, err := s.store.ReadRaw(msg.RawPath)
	if err != nil {
		return nil, nil, err
	}
	return msg, raw, nil
}

func cleanOptional(req addressBody) (to, cc, bcc []string, err error) {
	to, err = mailutil.Recipients(req.To, nil, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	cc, err = mailutil.Recipients(req.Cc, nil, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	bcc, err = mailutil.Recipients(req.Bcc, nil, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	return to, cc, bcc, nil
}

func splitAddrs(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func oneSubject(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

type errString string

func (e errString) Error() string { return string(e) }

func contentDisposition(filename string) string {
	filename = strings.ReplaceAll(filename, "\"", "")
	filename = strings.ReplaceAll(filename, "\r", "")
	filename = strings.ReplaceAll(filename, "\n", "")
	if filename == "" {
		filename = "attachment"
	}
	return "attachment; filename=\"" + filename + "\""
}
