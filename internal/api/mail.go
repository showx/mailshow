package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"mailshow/internal/deliver"
	"mailshow/internal/mailutil"
	"mailshow/internal/store"
)

type addressBody struct {
	FromAddr    string         `json:"from_addr"`
	To          []string       `json:"to"`
	Cc          []string       `json:"cc"`
	Bcc         []string       `json:"bcc"`
	Subject     string         `json:"subject"`
	Text        string         `json:"text"`
	InReplyTo   string         `json:"in_reply_to"`
	References  string         `json:"references"`
	DraftID     int64          `json:"draft_id"`
	Attachments []incomingFile `json:"attachments"`
}

type incomingFile struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Data        string `json:"data"`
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
	key := clientIP(r, s.cfg.TrustLoopbackProxy) + "|" + strings.ToLower(strings.TrimSpace(req.Email))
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
	if msg.Folder == "drafts" {
		files, err := s.store.DraftFiles(u.ID, id)
		if err != nil {
			s.fail(w, err)
			return
		}
		msg.Files = files
	}
	writeJSON(w, http.StatusOK, msg)
}

func (s *Server) setRead(w http.ResponseWriter, r *http.Request, u *store.Mailbox, p map[string]string) {
	id, err := paramID(p, "id")
	if err != nil {
		s.fail(w, err)
		return
	}
	var req struct {
		Read bool `json:"read"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.MarkRead(u.ID, id, req.Read); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) bulkMessages(w http.ResponseWriter, r *http.Request, u *store.Mailbox, _ map[string]string) {
	var req struct {
		IDs    []int64 `json:"ids"`
		Action string  `json:"action"`
		Folder string  `json:"folder"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.Bulk(u.ID, req.IDs, req.Action, req.Folder); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) contacts(w http.ResponseWriter, _ *http.Request, u *store.Mailbox, _ map[string]string) {
	items, err := s.store.Contacts(u.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	if items == nil {
		items = []store.Contact{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getPrefs(w http.ResponseWriter, _ *http.Request, u *store.Mailbox, _ map[string]string) {
	prefs, err := s.store.GetPrefs(u.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, prefs)
}

func (s *Server) savePrefs(w http.ResponseWriter, r *http.Request, u *store.Mailbox, _ map[string]string) {
	var req store.Prefs
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	req.Signature = strings.TrimSpace(req.Signature)
	if len([]rune(req.Signature)) > 2000 {
		writeErr(w, http.StatusBadRequest, "签名过长")
		return
	}
	if len(req.Rules) > 30 {
		writeErr(w, http.StatusBadRequest, "分拣规则不能超过 30 条")
		return
	}
	clean := make([]store.Rule, 0, len(req.Rules))
	for _, rule := range req.Rules {
		rule.Field = strings.TrimSpace(rule.Field)
		rule.Match = strings.TrimSpace(rule.Match)
		rule.Action = strings.TrimSpace(rule.Action)
		rule.Value = strings.TrimSpace(rule.Value)
		if len([]rune(rule.Value)) == 0 || len([]rune(rule.Value)) > 200 {
			writeErr(w, http.StatusBadRequest, "规则内容不正确")
			return
		}
		switch rule.Field {
		case "from", "subject", "to":
		default:
			writeErr(w, http.StatusBadRequest, "规则字段不正确")
			return
		}
		switch rule.Match {
		case "contains", "is":
		default:
			writeErr(w, http.StatusBadRequest, "规则匹配方式不正确")
			return
		}
		switch rule.Action {
		case "spam", "trash", "inbox", "star", "read":
		default:
			writeErr(w, http.StatusBadRequest, "规则动作不正确")
			return
		}
		clean = append(clean, rule)
	}
	req.Rules = clean
	if err := s.store.SavePrefs(u.ID, req); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, req)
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
	if err := s.readJSONLimit(w, r, &req, s.bodyLimit()); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.deliverMail(u, delegatedActor(r), req); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) sendDraft(w http.ResponseWriter, r *http.Request, u *store.Mailbox, p map[string]string) {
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
	files, err := s.store.DraftFiles(u.ID, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	req := addressBody{
		FromAddr:    msg.FromAddr,
		DraftID:     id,
		To:          splitAddrs(msg.ToAddrs),
		Cc:          splitAddrs(msg.CcAddrs),
		Bcc:         splitAddrs(msg.BccAddrs),
		Subject:     msg.Subject,
		Text:        msg.BodyText,
		InReplyTo:   msg.InReplyTo,
		References:  msg.References,
		Attachments: filesToIncoming(files),
	}
	if err := s.deliverMail(u, delegatedActor(r), req); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) saveDraft(w http.ResponseWriter, r *http.Request, u *store.Mailbox, p map[string]string) {
	var req addressBody
	if err := s.readJSONLimit(w, r, &req, s.bodyLimit()); err != nil {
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
	_, encoded, err := decodeFiles(req.Attachments, s.cfg.MaxMessageBytes)
	if err != nil {
		s.fail(w, err)
		return
	}
	rawFiles, _ := json.Marshal(encoded)
	from, err := s.deliver.SenderAddress(u, req.FromAddr)
	if err != nil {
		s.fail(w, err)
		return
	}
	newID, err := s.store.SaveDraft(u.ID, id, store.NewMessage{
		FromAddr:   from,
		FromName:   u.DisplayName,
		ToAddrs:    mailutil.Join(to),
		CcAddrs:    mailutil.Join(cc),
		BccAddrs:   mailutil.Join(bcc),
		Subject:    oneSubject(req.Subject),
		Text:       req.Text,
		InReplyTo:  oneSubject(req.InReplyTo),
		References: oneSubject(req.References),
		DraftFiles: string(rawFiles),
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": newID})
}

func (s *Server) deliverMail(u, actor *store.Mailbox, req addressBody) error {
	if len(req.Text) > 1_000_000 || len(req.Subject) > 998 {
		return errString("邮件内容过长")
	}
	to, cc, bcc, err := cleanOptional(req)
	if err != nil {
		return err
	}
	files, _, err := decodeFiles(req.Attachments, s.cfg.MaxMessageBytes)
	if err != nil {
		return err
	}
	from, err := s.deliver.SenderAddress(u, req.FromAddr)
	if err != nil {
		return err
	}
	raw, err := mailutil.Build(s.cfg.Hostname, mailutil.Compose{
		FromName:   u.DisplayName,
		FromAddr:   from,
		To:         to,
		Cc:         cc,
		Bcc:        bcc,
		Subject:    req.Subject,
		Text:       req.Text,
		InReplyTo:  req.InReplyTo,
		References: req.References,
		Files:      files,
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
		Actor:      actor,
		User:       u,
		DraftID:    req.DraftID,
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

func (s *Server) listBlocks(w http.ResponseWriter, _ *http.Request, u *store.Mailbox, _ map[string]string) {
	items, err := s.store.ListBlocks(u.ID)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) addBlock(w http.ResponseWriter, r *http.Request, u *store.Mailbox, _ map[string]string) {
	var req struct {
		Address string `json:"address"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.AddBlock(u.ID, req.Address); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) deleteBlock(w http.ResponseWriter, r *http.Request, u *store.Mailbox, _ map[string]string) {
	var req struct {
		Address string `json:"address"`
	}
	if err := readJSON(w, r, &req); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.store.DeleteBlock(u.ID, req.Address); err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) bodyLimit() int64 {
	n := s.cfg.MaxMessageBytes*2 + (1 << 20)
	if n < 2<<20 {
		n = 2 << 20
	}
	if n > 64<<20 {
		n = 64 << 20
	}
	return n
}

func decodeFiles(in []incomingFile, maxTotal int64) ([]mailutil.File, []store.DraftFile, error) {
	if len(in) > 10 {
		return nil, nil, errString("附件不能超过 10 个")
	}
	if maxTotal <= 0 {
		maxTotal = 25 << 20
	}
	var total int64
	files := make([]mailutil.File, 0, len(in))
	stored := make([]store.DraftFile, 0, len(in))
	for _, item := range in {
		data := strings.TrimSpace(item.Data)
		if data == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil {
			return nil, nil, errString("附件内容不正确")
		}
		if int64(len(raw)) > 20<<20 {
			return nil, nil, errString("单个附件不能超过 20 MB")
		}
		total += int64(len(raw))
		if total > maxTotal {
			return nil, nil, errString("附件总大小过大")
		}
		name := cleanUploadName(item.Filename)
		ctype := cleanUploadType(item.ContentType)
		files = append(files, mailutil.File{Filename: name, ContentType: ctype, Data: raw})
		stored = append(stored, store.DraftFile{
			Filename:    name,
			ContentType: ctype,
			Data:        base64.StdEncoding.EncodeToString(raw),
		})
	}
	return files, stored, nil
}

func filesToIncoming(files []store.DraftFile) []incomingFile {
	out := make([]incomingFile, 0, len(files))
	for _, file := range files {
		out = append(out, incomingFile{Filename: file.Filename, ContentType: file.ContentType, Data: file.Data})
	}
	return out
}

func cleanUploadName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(name)
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune("<>:\"|?*", r) {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return "attachment"
	}
	return name
}

func cleanUploadType(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, ";\r\n"); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if s == "" || strings.Contains(s, " ") || !strings.Contains(s, "/") {
		return "application/octet-stream"
	}
	return s
}

func contentDisposition(filename string) string {
	filename = strings.ReplaceAll(filename, "\"", "")
	filename = strings.ReplaceAll(filename, "\r", "")
	filename = strings.ReplaceAll(filename, "\n", "")
	if filename == "" {
		filename = "attachment"
	}
	return "attachment; filename=\"" + filename + "\""
}
