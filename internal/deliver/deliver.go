package deliver

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/smtp"
	"net/textproto"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-msgauth/dkim"

	"mailshow/internal/authcheck"
	"mailshow/internal/config"
	"mailshow/internal/filter"
	"mailshow/internal/mailutil"
	"mailshow/internal/store"
)

type SMTPError struct {
	Code   int
	Msg    string
	Public string
}

func (e *SMTPError) Error() string {
	return fmt.Sprintf("%d %s", e.Code, e.Msg)
}

func smtpErr(code int, msg, public string) *SMTPError {
	return &SMTPError{Code: code, Msg: msg, Public: public}
}

type Service struct {
	cfg      *config.Config
	store    *store.Store
	keys     map[string]*rsa.PrivateKey
	selector string
	pump     sync.Mutex
}

func New(cfg *config.Config, st *store.Store, keys map[string]*rsa.PrivateKey) *Service {
	if keys == nil {
		keys = map[string]*rsa.PrivateKey{}
	}
	selector := cfg.DKIMSelector
	if selector == "" {
		selector = "mail"
	}
	return &Service{cfg: cfg, store: st, keys: keys, selector: selector}
}

type Input struct {
	Submission bool
	Actor      *store.Mailbox // Login identity for delegated web submissions.
	DraftID    int64
	User       *store.Mailbox
	MailFrom   string
	Recipients []string
	Raw        []byte
	Remote     string
	Helo       string
}

func (d *Service) CheckMailFrom(user *store.Mailbox, from string) error {
	_, err := envelopeOwner(d.store.DeliveryQueries, user, from)
	return err
}

// RejectInboundSender 拒绝在收信端口冒充本域发件人。空发件人是退信，允许通过。
func (d *Service) RejectInboundSender(from string) error {
	if from == "" {
		return nil
	}
	local, err := isActiveLocal(d.store.DeliveryQueries, from)
	if err != nil {
		return err
	}
	if local {
		return smtpErr(550, "5.7.1 unauthenticated local sender", "本域地址请使用提交端口发信")
	}
	return nil
}

func (d *Service) CheckRcpt(submission bool, rcpt string) error {
	email, err := mailutil.CanonicalEmail(rcpt)
	if err != nil {
		return smtpErr(501, "5.1.3 bad address", "收件人格式不正确")
	}
	_, _, err = d.expand(d.store.DeliveryQueries, email, submission, 0, map[string]bool{})
	return err
}

func (d *Service) Accept(in Input) error {
	if len(in.Raw) == 0 {
		return smtpErr(550, "5.6.0 empty message", "邮件是空的")
	}
	if int64(len(in.Raw)) > d.cfg.MaxMessageBytes {
		return smtpErr(552, "5.3.4 message too big", "邮件过大")
	}
	if in.Submission && in.User == nil {
		return smtpErr(530, "5.7.0 authentication required", "请先登录")
	}
	recipients, err := normalizeRcpts(in.Recipients)
	if err != nil {
		return err
	}
	if len(recipients) == 0 {
		return smtpErr(550, "5.1.3 no recipients", "没有收件人")
	}
	raw := mailutil.EnsureCRLF(in.Raw)
	var author string
	if !in.Submission {
		raw = append(receivedHeader(d.cfg.Hostname, in.Remote, in.Helo), raw...)
	} else {
		author, err = authorAddress(raw)
		if err != nil {
			return err
		}
		raw, err = d.sign(raw, domainOf(author))
		if err != nil {
			return smtpErr(451, "4.3.0 signing failed", "DKIM 签名失败")
		}
	}

	parsed := mailutil.Parse(raw)
	summary := ""
	suspicious := false
	if !in.Submission {
		summary, suspicious = authcheck.Summarize(raw, remoteIP(in.Remote), in.MailFrom)
	}
	size := int64(len(raw))
	return d.store.DeliverRaw(raw, func(tx *store.DeliveryQueries, rel string) error {
		seenBox := map[int64]bool{}
		seenRemote := map[string]bool{}
		sender := in.MailFrom
		var submittingBox *store.Mailbox
		if in.Submission {
			var err error
			submittingBox, err = tx.GetMailbox(in.User.ID)
			if err != nil {
				return err
			}
			if in.Actor != nil {
				allowed, err := tx.CanAccessMailbox(in.Actor.ID, submittingBox.ID)
				if err != nil {
					return err
				}
				if !allowed {
					return smtpErr(550, "5.7.1 mailbox access revoked", "当前账号已失去此邮箱的授权")
				}
			}
			owner, err := envelopeOwner(tx, submittingBox, in.MailFrom)
			if err != nil {
				return err
			}
			if _, err := senderAddress(tx, owner, author); err != nil {
				return err
			}
			sender = owner.Email
			if in.DraftID > 0 {
				if err := tx.DiscardDraft(submittingBox.ID, in.DraftID); err != nil {
					return err
				}
			}
		}
		localHeader := false
		if !in.Submission {
			var err error
			localHeader, err = isActiveLocal(tx, parsed.FromAddr)
			if err != nil {
				return err
			}
		}
		for _, rcpt := range recipients {
			boxes, remotes, err := d.expand(tx, rcpt, in.Submission, 0, map[string]bool{})
			if err != nil {
				return recipientError(rcpt, err)
			}
			for _, box := range boxes {
				if seenBox[box.ID] {
					continue
				}
				seenBox[box.ID] = true
				if err := checkQuota(tx, box, size); err != nil {
					return recipientError(rcpt, err)
				}
				folder, read, star := "inbox", false, false
				if !in.Submission {
					folder, read, star, err = inboxDisposition(tx, box.ID, parsed, suspicious || localHeader)
					if err != nil {
						return err
					}
				}
				msg := messageFromParsed(box.ID, folder, parsed, rel, size, read, "")
				msg.Starred, msg.AuthSummary = star, summary
				if _, err := tx.AddMessage(msg); err != nil {
					return err
				}
			}
			from := sender
			if !in.Submission {
				from = "postmaster@" + domainOf(rcpt)
			}
			for _, remote := range remotes {
				if seenRemote[remote] {
					continue
				}
				seenRemote[remote] = true
				if err := tx.Enqueue(from, remote, rel); err != nil {
					return err
				}
			}
		}
		if !in.Submission {
			return nil
		}
		// The new queue rows are already visible here, as is any inbox copy sent to self.
		if len(seenRemote) > 0 && d.cfg.OutboundPerHour > 0 {
			count, err := tx.CountOutboundSince(sender, time.Now().Add(-time.Hour))
			if err != nil {
				return err
			}
			if count > d.cfg.OutboundPerHour {
				return smtpErr(450, "4.7.1 rate limited", "这个小时外发的收件人太多，请稍后再试")
			}
		}
		if err := checkQuota(tx, submittingBox, size); err != nil {
			return err
		}
		bcc := envelopeOnly(recipients, parsed.To, parsed.Cc)
		sent := messageFromParsed(submittingBox.ID, "sent", parsed, rel, size, true, mailutil.Join(bcc))
		sent.AuthSummary = "本站已登录提交"
		if in.Actor != nil {
			sent.AuthSummary = "由 " + in.Actor.Email + " 通过邮箱授权发送"
		}
		_, err := tx.AddMessage(sent)
		return err
	})
}

func inboxDisposition(tx *store.DeliveryQueries, mailboxID int64, parsed mailutil.Parsed, suspicious bool) (string, bool, bool, error) {
	blocked, err := tx.IsBlocked(mailboxID, parsed.FromAddr)
	if err != nil {
		return "", false, false, err
	}
	folder := "inbox"
	if blocked || suspicious {
		folder = "spam"
	}
	prefs, err := tx.GetPrefs(mailboxID)
	if err != nil {
		return "", false, false, err
	}
	rules := make([]filter.Rule, len(prefs.Rules))
	for i, rule := range prefs.Rules {
		rules[i] = filter.Rule(rule)
	}
	folder, read, star := filter.Apply(rules, parsed.FromAddr, parsed.FromName, mailutil.Join(parsed.To), parsed.Subject, folder)
	return folder, read, star, nil
}

func recipientError(rcpt string, err error) error {
	var se *SMTPError
	if errors.As(err, &se) {
		return smtpErr(se.Code, se.Msg, fmt.Sprintf("无法投递给 %s，%s", rcpt, se.Public))
	}
	return err
}

func (d *Service) Run(ctx context.Context) {
	if err := d.store.ResetSending(); err != nil {
		slog.Error("恢复发送队列失败", "err", err)
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.PumpOnce(ctx)
		}
	}
}

func (d *Service) PumpOnce(ctx context.Context) {
	if !d.pump.TryLock() {
		return
	}
	defer d.pump.Unlock()
	const workers, perDomain = 4, 2
	done := make(chan struct{}, workers)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	active := 0
	for {
		if ctx.Err() != nil {
			for active > 0 {
				<-done
				active--
			}
			return
		}
		if active < workers {
			items, err := d.store.ClaimDue(workers-active, perDomain)
			if err != nil {
				slog.Error("读取发送队列失败", "err", err)
			}
			for _, item := range items {
				active++
				go func(item store.QueueItem) {
					d.deliverItem(ctx, item)
					done <- struct{}{}
				}(item)
			}
		}
		if active == 0 {
			return
		}
		select {
		case <-done:
			active--
		case <-ticker.C:
		case <-ctx.Done():
		}
	}
}

func (d *Service) deliverItem(ctx context.Context, item store.QueueItem) {
	err := d.sendOne(ctx, item.MailFrom, item.RcptTo, item.RawPath)
	switch {
	case err == nil:
		err = d.store.MarkQueueSent(item.ID)
	case ctx.Err() != nil:
		err = d.store.ReleaseDelivery(item.ID)
	default:
		slog.Info("外发失败", "to", item.RcptTo, "err", err)
		final, markErr := d.store.MarkQueueFailed(item.ID, item.Attempts+1, err.Error(), permanentDeliveryError(err))
		if markErr == nil && final {
			d.bounce(item.MailFrom, item.RcptTo, err.Error(), item.RawPath)
		}
		err = markErr
	}
	if err != nil {
		slog.Error("更新外发队列失败", "id", item.ID, "err", err)
	}
}

func (d *Service) expand(tx *store.DeliveryQueries, email string, submission bool, depth int, seen map[string]bool) ([]*store.Mailbox, []string, error) {
	if depth > 5 || seen[email] {
		return nil, nil, smtpErr(550, "5.4.6 alias loop or depth exceeded", "别名存在循环或层数过多")
	}
	if _, done := seen[email]; done {
		return nil, nil, nil
	}
	seen[email] = true
	defer func() { seen[email] = false }()
	_, domain, err := mailutil.Split(email)
	if err != nil {
		return nil, nil, smtpErr(501, "5.1.3 bad address", "地址无效")
	}
	dom, err := tx.GetDomainByName(domain)
	if errors.Is(err, store.ErrNotFound) {
		if depth == 0 && !submission {
			return nil, nil, smtpErr(550, "5.7.1 relay access denied", "拒绝向非本域地址中继")
		}
		if depth > 0 && !d.cfg.ExternalForward() {
			return nil, nil, smtpErr(550, "5.7.1 forwarding denied", "这个域名不允许把别名转到外域")
		}
		return nil, []string{email}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !dom.Active {
		return nil, nil, smtpErr(550, "5.1.1 domain disabled", "域名已停用")
	}
	if mb, err := tx.GetMailboxByEmail(email); err == nil {
		if !mb.Active {
			return nil, nil, smtpErr(550, "5.2.1 mailbox disabled", "邮箱已停用")
		}
		return []*store.Mailbox{mb}, nil, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, nil, err
	}
	local, _, _ := mailutil.Split(email)
	alias, err := tx.FindAlias(dom.ID, local)
	if errors.Is(err, store.ErrNotFound) {
		alias, err = tx.FindAlias(dom.ID, "*")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, smtpErr(550, "5.1.1 user unknown", "用户不存在")
	}
	if err != nil {
		return nil, nil, err
	}
	var boxes []*store.Mailbox
	var remote []string
	for _, dest := range alias.Destinations {
		nextBoxes, nextRemote, err := d.expand(tx, dest, submission, depth+1, seen)
		if err != nil {
			return nil, nil, err
		}
		boxes = append(boxes, nextBoxes...)
		remote = append(remote, nextRemote...)
	}
	if len(alias.Destinations) == 0 {
		return nil, nil, smtpErr(550, "5.1.1 user unknown", "用户不存在")
	}
	return boxes, remote, nil
}

func (d *Service) bounce(from, rcpt, reason, rawPath string) {
	canonical, err := mailutil.CanonicalEmail(from)
	if err != nil || canonical == "" || strings.HasPrefix(canonical, "mailer-daemon@") {
		return
	}
	mb, err := d.store.GetMailboxByEmail(canonical)
	if err != nil || !mb.Active {
		slog.Info("退信留在队列里，发件人不在本站", "from", from, "to", rcpt)
		return
	}
	original, _ := d.store.ReadRaw(rawPath)
	if isAutoSubmitted(original) {
		return
	}
	subject := ""
	if len(original) > 0 {
		subject = mailutil.Parse(original).Subject
	}
	raw, err := mailutil.BuildBounce(d.cfg.Hostname, canonical, rcpt, reason, subject)
	if err != nil {
		slog.Warn("生成退信失败", "err", err)
		return
	}
	parsed := mailutil.Parse(raw)
	err = d.store.DeliverRaw(raw, func(tx *store.DeliveryQueries, rel string) error {
		msg := messageFromParsed(mb.ID, "inbox", parsed, rel, int64(len(raw)), false, "")
		current, err := tx.GetMailbox(mb.ID)
		if err != nil {
			return err
		}
		if !current.Active {
			return smtpErr(550, "5.2.1 mailbox disabled", "邮箱已停用")
		}
		if err := checkQuota(tx, current, msg.Size); err != nil {
			return err
		}
		_, err = tx.AddMessage(msg)
		return err
	})
	if err != nil {
		slog.Warn("投递退信失败", "err", err)
	}
}

func permanentDeliveryError(err error) bool {
	var te *textproto.Error
	if errors.As(err, &te) {
		return te.Code >= 500 && te.Code < 600
	}
	return false
}

func isAutoSubmitted(raw []byte) bool {
	head := raw
	if i := bytes.Index(raw, []byte("\r\n\r\n")); i >= 0 {
		head = raw[:i]
	}
	return bytes.Contains(bytes.ToLower(head), []byte("auto-submitted:"))
}

func checkQuota(tx *store.DeliveryQueries, mb *store.Mailbox, add int64) error {
	if mb.QuotaBytes <= 0 {
		return nil
	}
	used, err := tx.Usage(mb.ID)
	if err != nil {
		return err
	}
	if add > mb.QuotaBytes-used {
		return smtpErr(452, "4.2.2 over quota", "邮箱容量已满")
	}
	return nil
}

func isActiveLocal(db *store.DeliveryQueries, email string) (bool, error) {
	_, domain, err := mailutil.Split(email)
	if err != nil {
		return false, nil
	}
	dom, err := db.GetDomainByName(domain)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return dom.Active, nil
}

func (d *Service) sign(raw []byte, domain string) ([]byte, error) {
	if len(d.keys) == 0 {
		return raw, nil
	}
	key := d.keys[domain]
	if key == nil {
		return raw, nil
	}
	var buf bytes.Buffer
	err := dkim.Sign(&buf, bytes.NewReader(raw), &dkim.SignOptions{
		Domain:                 domain,
		Selector:               d.selector,
		Signer:                 key,
		Hash:                   crypto.SHA256,
		HeaderCanonicalization: dkim.CanonicalizationRelaxed,
		BodyCanonicalization:   dkim.CanonicalizationRelaxed,
	})
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (d *Service) sendOne(ctx context.Context, from, to, rel string) error {
	raw, err := d.store.ReadRaw(rel)
	if err != nil {
		return err
	}
	raw = mailutil.EnsureCRLF(raw)
	if d.cfg.RelayHost != "" {
		return d.dialAndSend(ctx, d.cfg.RelayHost, fmt.Sprintf("%d", d.cfg.RelayPort), true, from, to, raw)
	}
	return d.sendMX(ctx, from, to, raw)
}

func (d *Service) sendMX(ctx context.Context, from, to string, raw []byte) error {
	_, domain, err := mailutil.Split(to)
	if err != nil {
		return err
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	mxs, lookupErr := net.DefaultResolver.LookupMX(lookupCtx, domain)
	hosts, err := mxHosts(domain, mxs, lookupErr)
	if err != nil {
		return err
	}
	var last error
	for _, host := range hosts {
		err := d.dialAndSend(ctx, host, "25", false, from, to, raw)
		if err == nil {
			return nil
		}
		last = err
	}
	return last
}

func mxHosts(domain string, mxs []*net.MX, lookupErr error) ([]string, error) {
	if len(mxs) == 0 {
		// Go reports an absent MX record as either an empty list or IsNotFound.
		var dnsErr *net.DNSError
		if lookupErr != nil && !(errors.As(lookupErr, &dnsErr) && dnsErr.IsNotFound) {
			return nil, lookupErr
		}
		return []string{domain}, nil
	}
	if len(mxs) == 1 && mxs[0].Pref == 0 && mxs[0].Host == "." {
		return nil, &textproto.Error{Code: 556, Msg: "5.1.10 " + domain + " does not accept mail (null MX)"}
	}
	var hosts []string
	for _, mx := range mxs {
		if host := strings.TrimSuffix(mx.Host, "."); host != "" {
			hosts = append(hosts, host)
		}
		if len(hosts) == 3 {
			break
		}
	}
	if len(hosts) == 0 {
		return nil, fmt.Errorf("%s 没有可用的 MX", domain)
	}
	return hosts, nil
}

func (d *Service) dialAndSend(ctx context.Context, host, port string, relay bool, from, to string, raw []byte) error {
	addr := net.JoinHostPort(host, port)
	dialer := &net.Dialer{Timeout: 20 * time.Second}
	var conn net.Conn
	var err error
	tlsConfig := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if relay && d.cfg.RelayImplicitTLS {
		tlsDialer := tls.Dialer{NetDialer: dialer, Config: tlsConfig}
		conn, err = tlsDialer.DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	defer conn.Close()
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopCancel()
	_ = conn.SetDeadline(time.Now().Add(60 * time.Second))
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer client.Close()
	if err := client.Hello(d.cfg.Hostname); err != nil {
		return err
	}
	if relay && d.cfg.RelayImplicitTLS {
		// 465 端口在握手前就已经是 TLS。
	} else if relay && d.cfg.RelaySTARTTLS() {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			return errors.New("中继服务器不支持 STARTTLS")
		}
		if err := client.StartTLS(tlsConfig); err != nil {
			return err
		}
	} else if !relay {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsConfig); err != nil {
				return err
			}
		}
	}
	if relay && d.cfg.RelayUser != "" {
		if err := client.Auth(smtp.PlainAuth("", d.cfg.RelayUser, d.cfg.RelayPassword, host)); err != nil {
			return err
		}
	}
	if err := client.Mail(from); err != nil {
		return err
	}
	if err := client.Rcpt(to); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(raw); err != nil {
		_ = w.Close()
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// The peer has acknowledged DATA. A later QUIT error must not retry delivery.
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	_ = client.Quit()
	return nil
}

func messageFromParsed(mailboxID int64, folder string, parsed mailutil.Parsed, rel string, size int64, read bool, bcc string) store.NewMessage {
	created := time.Now()
	if folder == "inbox" && !parsed.Date.IsZero() {
		created = parsed.Date
	}
	return store.NewMessage{
		MailboxID:   mailboxID,
		Folder:      folder,
		FromAddr:    parsed.FromAddr,
		FromName:    parsed.FromName,
		ToAddrs:     mailutil.Join(parsed.To),
		CcAddrs:     mailutil.Join(parsed.Cc),
		BccAddrs:    bcc,
		Subject:     parsed.Subject,
		Text:        parsed.Text,
		HTML:        parsed.HTML,
		Attachments: parsed.Attachments,
		RawPath:     rel,
		MessageID:   parsed.MessageID,
		InReplyTo:   parsed.InReplyTo,
		References:  parsed.References,
		Read:        read,
		Size:        size,
		Truncated:   parsed.Truncated,
		CreatedAt:   created,
	}
}

func normalizeRcpts(list []string) ([]string, error) {
	out, err := mailutil.Recipients(list, nil, nil)
	if err != nil {
		return nil, smtpErr(501, "5.1.3 bad address", err.Error())
	}
	return out, nil
}

func envelopeOnly(envelope, to, cc []string) []string {
	known := map[string]bool{}
	for _, item := range append(append([]string{}, to...), cc...) {
		known[item] = true
	}
	var bcc []string
	for _, item := range envelope {
		if !known[item] {
			bcc = append(bcc, item)
		}
	}
	return bcc
}

func remoteIP(remote string) net.IP {
	host := remote
	if h, _, err := net.SplitHostPort(remote); err == nil {
		host = h
	}
	return net.ParseIP(host)
}

func domainOf(email string) string {
	_, domain, err := mailutil.Split(email)
	if err != nil {
		return ""
	}
	return domain
}

func receivedHeader(hostname, remote, helo string) []byte {
	helo = sanitizeToken(helo)
	remote = sanitizeToken(remote)
	if helo == "" {
		helo = "unknown"
	}
	if remote == "" {
		remote = "unknown"
	}
	id := "m"
	buf := make([]byte, 4)
	_, _ = rand.Read(buf)
	id = hex.EncodeToString(buf)
	line := fmt.Sprintf("Received: from %s (%s) by %s with ESMTP id %s; %s\r\n",
		helo, remote, hostname, id, time.Now().Format(time.RFC1123Z))
	return []byte(line)
}

func sanitizeToken(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	s = strings.TrimSpace(s)
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}
