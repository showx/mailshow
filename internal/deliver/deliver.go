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
	User       *store.Mailbox
	MailFrom   string
	Recipients []string
	Raw        []byte
	Remote     string
	Helo       string
}

func (d *Service) CheckMailFrom(user *store.Mailbox, from string) error {
	if user == nil {
		return smtpErr(530, "5.7.0 authentication required", "请先登录")
	}
	if from == "" {
		return smtpErr(550, "5.7.1 sender required", "发件人不能为空")
	}
	canonical, err := mailutil.CanonicalEmail(from)
	if err != nil {
		return smtpErr(501, "5.1.7 bad sender", "发件人格式不正确")
	}
	if !user.IsAdmin && canonical != user.Email {
		return smtpErr(550, "5.7.1 sender rejected", "只能使用自己的邮箱地址发信")
	}
	if _, err := d.store.GetMailboxByEmail(canonical); err != nil {
		return smtpErr(550, "5.7.1 sender rejected", "发件人必须是本站邮箱")
	}
	return nil
}

// RejectInboundSender 拒绝在收信端口冒充本域发件人。空发件人是退信，允许通过。
func (d *Service) RejectInboundSender(from string) error {
	if from == "" {
		return nil
	}
	if d.isLocalAddress(from) {
		return smtpErr(550, "5.7.1 unauthenticated local sender", "本域地址请使用提交端口发信")
	}
	return nil
}

func (d *Service) CheckRcpt(submission bool, rcpt string) error {
	email, err := mailutil.CanonicalEmail(rcpt)
	if err != nil {
		return smtpErr(501, "5.1.3 bad address", "收件人格式不正确")
	}
	_, domain, _ := mailutil.Split(email)
	dom, err := d.store.GetDomainByName(domain)
	local := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if local && !dom.Active {
		return smtpErr(550, "5.1.1 domain disabled", "域名已停用")
	}
	if !local && !submission {
		return smtpErr(550, "5.7.1 relay access denied", "拒绝向非本域地址中继")
	}
	if !local {
		return nil
	}
	_, _, err = d.expand(email, 0, map[string]bool{})
	return err
}

func (d *Service) Accept(in Input) error {
	if len(in.Raw) == 0 {
		return smtpErr(550, "5.6.0 empty message", "邮件是空的")
	}
	if int64(len(in.Raw)) > d.cfg.MaxMessageBytes {
		return smtpErr(552, "5.3.4 message too big", "邮件过大")
	}
	if in.Submission {
		if err := d.CheckMailFrom(in.User, in.MailFrom); err != nil {
			return err
		}
		if err := d.checkQuota(in.User.ID, int64(len(in.Raw))); err != nil {
			return err
		}
	}
	recipients, err := normalizeRcpts(in.Recipients)
	if err != nil {
		return err
	}
	if len(recipients) == 0 {
		return smtpErr(550, "5.1.3 no recipients", "没有收件人")
	}
	if in.Submission {
		if err := d.enforceRate(in.MailFrom, recipients); err != nil {
			return err
		}
	}
	raw := mailutil.EnsureCRLF(in.Raw)
	if !in.Submission {
		raw = append(receivedHeader(d.cfg.Hostname, in.Remote, in.Helo), raw...)
	} else {
		signed, err := d.sign(raw)
		if err != nil {
			return smtpErr(451, "4.3.0 signing failed", "DKIM 签名失败")
		}
		raw = signed
	}

	parsed := mailutil.Parse(raw)
	summary := ""
	suspicious := false
	if !in.Submission {
		summary, suspicious = authcheck.Summarize(raw, remoteIP(in.Remote), in.MailFrom)
	}
	rel, err := d.store.WriteRaw(raw)
	if err != nil {
		return err
	}

	seenBox := map[int64]bool{}
	type job struct{ from, to string }
	var jobs []job
	delivered := 0
	quotaFail := 0
	resolveFail := 0

	for _, rcpt := range recipients {
		_, domain, _ := mailutil.Split(rcpt)
		dom, err := d.store.GetDomainByName(domain)
		local := err == nil && dom.Active
		if !local {
			if in.Submission {
				jobs = append(jobs, job{from: in.MailFrom, to: rcpt})
			}
			continue
		}
		boxes, remotes, err := d.expand(rcpt, 0, map[string]bool{})
		if err != nil {
			resolveFail++
			continue
		}
		for _, box := range boxes {
			if seenBox[box.ID] {
				continue
			}
			if err := d.checkQuota(box.ID, int64(len(raw))); err != nil {
				quotaFail++
				continue
			}
			seenBox[box.ID] = true
			folder := "inbox"
			read := false
			star := false
			if !in.Submission {
				if blocked, err := d.store.IsBlocked(box.ID, parsed.FromAddr); err == nil && blocked {
					folder = "spam"
				} else if parsed.FromAddr != "" && d.isLocalAddress(parsed.FromAddr) {
					folder = "spam"
				} else if suspicious {
					folder = "spam"
				}
				if prefs, err := d.store.GetPrefs(box.ID); err == nil {
					rules := make([]filter.Rule, len(prefs.Rules))
					for i, rule := range prefs.Rules {
						rules[i] = filter.Rule{Field: rule.Field, Match: rule.Match, Value: rule.Value, Action: rule.Action}
					}
					folder, read, star = filter.Apply(rules, parsed.FromAddr, parsed.FromName, mailutil.Join(parsed.To), parsed.Subject, folder)
				}
			}
			msg := messageFromParsed(box.ID, folder, parsed, rel, int64(len(raw)), read, "")
			msg.Starred = star
			msg.AuthSummary = summary
			if _, err := d.store.AddMessage(msg); err != nil {
				return err
			}
			delivered++
		}
		for _, remote := range remotes {
			from := in.MailFrom
			if !d.isLocalAddress(from) {
				from = "postmaster@" + domain
			}
			jobs = append(jobs, job{from: from, to: remote})
		}
	}

	if delivered == 0 && len(jobs) == 0 {
		d.store.RemoveRawIfUnused(rel)
		if quotaFail > 0 && resolveFail == 0 {
			return smtpErr(452, "4.2.2 over quota", "邮箱容量已满")
		}
		return smtpErr(550, "5.1.1 user unknown", "没有可投递的收件人")
	}

	if in.Submission && in.User != nil {
		bcc := envelopeOnly(recipients, parsed.To, parsed.Cc)
		sent := messageFromParsed(in.User.ID, "sent", parsed, rel, int64(len(raw)), true, mailutil.Join(bcc))
		sent.AuthSummary = "本站已登录提交"
		_, err := d.store.AddMessage(sent)
		if err != nil {
			slog.Warn("保存已发送副本失败", "err", err)
		}
	}
	for _, job := range jobs {
		if err := d.store.Enqueue(job.from, job.to, rel); err != nil {
			return err
		}
	}
	return nil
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
	items, err := d.store.ClaimDue(20)
	if err != nil {
		slog.Error("读取发送队列失败", "err", err)
		return
	}
	for _, item := range items {
		err := d.sendOne(ctx, item.MailFrom, item.RcptTo, item.RawPath)
		if err != nil {
			slog.Info("外发失败", "to", item.RcptTo, "err", err)
			final, markErr := d.store.MarkQueueFailed(item.ID, item.Attempts+1, err.Error(), permanentDeliveryError(err))
			if markErr == nil && final {
				d.bounce(item.MailFrom, item.RcptTo, err.Error(), item.RawPath)
			}
			continue
		}
		_ = d.store.MarkQueueSent(item.ID)
	}
}

func (d *Service) expand(email string, depth int, seen map[string]bool) ([]*store.Mailbox, []string, error) {
	if depth > 5 || seen[email] {
		return nil, nil, nil
	}
	seen[email] = true
	_, domain, err := mailutil.Split(email)
	if err != nil {
		return nil, nil, smtpErr(501, "5.1.3 bad address", "地址无效")
	}
	dom, err := d.store.GetDomainByName(domain)
	if errors.Is(err, store.ErrNotFound) {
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
	if mb, err := d.store.GetMailboxByEmail(email); err == nil {
		if !mb.Active {
			return nil, nil, smtpErr(550, "5.2.1 mailbox disabled", "邮箱已停用")
		}
		return []*store.Mailbox{mb}, nil, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, nil, err
	}
	local, _, _ := mailutil.Split(email)
	alias, err := d.store.FindAlias(dom.ID, local)
	if errors.Is(err, store.ErrNotFound) {
		alias, err = d.store.FindAlias(dom.ID, "*")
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
		nextBoxes, nextRemote, err := d.expand(dest, depth+1, seen)
		if err != nil {
			return nil, nil, err
		}
		boxes = append(boxes, nextBoxes...)
		remote = append(remote, nextRemote...)
	}
	if len(boxes)+len(remote) == 0 {
		return nil, nil, smtpErr(550, "5.1.1 user unknown", "用户不存在")
	}
	return boxes, remote, nil
}

func (d *Service) enforceRate(from string, recipients []string) error {
	if d.cfg.OutboundPerHour <= 0 {
		return nil
	}
	n := d.externalCount(recipients)
	if n == 0 {
		return nil
	}
	canonical, err := mailutil.CanonicalEmail(from)
	if err != nil {
		return nil
	}
	used, err := d.store.CountOutboundSince(canonical, time.Now().Add(-time.Hour))
	if err != nil {
		return err
	}
	if used+n > d.cfg.OutboundPerHour {
		return smtpErr(450, "4.7.1 rate limited", "这个小时外发的收件人太多，请稍后再试")
	}
	return nil
}

func (d *Service) externalCount(recipients []string) int {
	seen := map[string]struct{}{}
	for _, rcpt := range recipients {
		if !d.isLocalAddress(rcpt) {
			seen[rcpt] = struct{}{}
			continue
		}
		_, remote, err := d.expand(rcpt, 0, map[string]bool{})
		if err != nil {
			continue
		}
		for _, item := range remote {
			seen[item] = struct{}{}
		}
	}
	return len(seen)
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
	if err := d.checkQuota(mb.ID, int64(len(raw))); err != nil {
		slog.Warn("退信因容量未投递", "mailbox", mb.Email)
		return
	}
	rel, err := d.store.WriteRaw(raw)
	if err != nil {
		slog.Warn("保存退信失败", "err", err)
		return
	}
	parsed := mailutil.Parse(raw)
	if _, err := d.store.AddMessage(messageFromParsed(mb.ID, "inbox", parsed, rel, int64(len(raw)), false, "")); err != nil {
		d.store.RemoveRawIfUnused(rel)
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

func (d *Service) checkQuota(id int64, add int64) error {
	mb, err := d.store.GetMailbox(id)
	if err != nil {
		return err
	}
	if mb.QuotaBytes <= 0 {
		return nil
	}
	used, err := d.store.Usage(id)
	if err != nil {
		return err
	}
	if used+add > mb.QuotaBytes {
		return smtpErr(452, "4.2.2 over quota", "邮箱容量已满")
	}
	return nil
}

func (d *Service) isLocalAddress(email string) bool {
	email, err := mailutil.CanonicalEmail(email)
	if err != nil {
		return false
	}
	_, domain, _ := mailutil.Split(email)
	dom, err := d.store.GetDomainByName(domain)
	return err == nil && dom.Active
}

func (d *Service) sign(raw []byte) ([]byte, error) {
	if len(d.keys) == 0 {
		return raw, nil
	}
	parsed := mailutil.Parse(raw)
	key := d.keys[domainOf(parsed.FromAddr)]
	if key == nil {
		return raw, nil
	}
	var buf bytes.Buffer
	err := dkim.Sign(&buf, bytes.NewReader(raw), &dkim.SignOptions{
		Domain:                 domainOf(parsed.FromAddr),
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
	mxs, err := net.DefaultResolver.LookupMX(lookupCtx, domain)
	hosts := make([]string, 0, 3)
	if err != nil || len(mxs) == 0 {
		hosts = append(hosts, domain)
	} else {
		for _, mx := range mxs {
			host := strings.TrimSuffix(mx.Host, ".")
			if host == "" || host == "." {
				continue
			}
			hosts = append(hosts, host)
			if len(hosts) == 3 {
				break
			}
		}
	}
	if len(hosts) == 0 {
		hosts = append(hosts, domain)
	}
	var last error
	for _, host := range hosts {
		err := d.dialAndSend(ctx, host, "25", false, from, to, raw)
		if err == nil {
			return nil
		}
		last = err
	}
	if last == nil {
		last = errors.New("没有可用的 MX")
	}
	return last
}

func (d *Service) dialAndSend(ctx context.Context, host, port string, relay bool, from, to string, raw []byte) error {
	addr := net.JoinHostPort(host, port)
	dialer := &net.Dialer{Timeout: 20 * time.Second}
	var conn net.Conn
	var err error
	tlsConfig := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if relay && d.cfg.RelayImplicitTLS {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsConfig)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	defer conn.Close()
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
	return client.Quit()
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
