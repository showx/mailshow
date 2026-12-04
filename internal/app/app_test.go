package app_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"mailshow/internal/app"
	"mailshow/internal/config"
	"mailshow/internal/store"
)

func TestRunWithoutWeb(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	for _, tc := range []struct {
		name    string
		setting string
		noWeb   bool
	}{
		{"config", "disable_web: true\n", false},
		{"flag", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.yaml")
			yaml := tc.setting + "http_listen: " + occupied.Addr().String() +
				"\nsmtp_listen: 127.0.0.1:0\nsubmission_listen: 127.0.0.1:0\n"
			if err := os.WriteFile(path, []byte(yaml), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.LoadForService(path, tc.noWeb)
			if err != nil {
				t.Fatal(err)
			}
			service, err := app.Open(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer service.Close()
			if service.Handler != nil {
				t.Fatal("关闭网页时仍创建了 HTTP 处理器")
			}
			if _, err := os.Stat(filepath.Join(cfg.DataDir, "jwt.secret")); !os.IsNotExist(err) {
				t.Fatalf("关闭网页时不应生成登录密钥: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := service.Run(ctx); err != nil {
				t.Fatalf("网页端口已被占用时邮局应能独立启动: %v", err)
			}
			if service.Inbound.AddrString() == cfg.SMTPListen || service.Submission.AddrString() == cfg.SubmissionListen {
				t.Fatal("SMTP 服务没有绑定端口")
			}
		})
	}
}

func TestMailFlow(t *testing.T) {
	store.HashCost = bcrypt.MinCost
	sinkAddr, got := startSink(t)
	host, portText, _ := net.SplitHostPort(sinkAddr)
	port, _ := strconv.Atoi(portText)
	tlsOff := false
	dir := t.TempDir()
	cfg := &config.Config{
		HTTPListen:        "127.0.0.1:0",
		SMTPListen:        "127.0.0.1:0",
		SubmissionListen:  "127.0.0.1:0",
		Hostname:          "mail.example.com",
		DataDir:           dir,
		WebDir:            filepath.Join(dir, "missing-web"),
		MaxMessageBytes:   5 << 20,
		AllowInsecureAuth: true,
		AdminEmail:        "admin@example.com",
		AdminPassword:     "admin123456",
		AdminName:         "管理员",
		RelayHost:         host,
		RelayPort:         port,
		RelayTLS:          &tlsOff,
		DKIMSelector:      "mail",
	}
	application, err := app.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	if err := application.Inbound.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = application.Inbound.Serve() }()

	ts := httptest.NewServer(application.Handler)
	t.Cleanup(ts.Close)

	admin := login(t, ts.URL, "admin@example.com", "admin123456")
	var created struct {
		ID int64 `json:"id"`
	}
	apiJSON(t, ts.URL, "POST", "/api/admin/mailboxes", admin.Token, map[string]any{
		"domain_id":    domainID(t, ts.URL, admin.Token),
		"local_part":   "user",
		"display_name": "用户",
		"password":     "user123456",
		"quota_mb":     1024,
	}, &created)
	apiJSON(t, ts.URL, "POST", "/api/admin/aliases", admin.Token, map[string]any{
		"domain_id":    domainID(t, ts.URL, admin.Token),
		"source":       "info",
		"destinations": []string{"user@example.com"},
	}, nil)

	smtpSend(t, application.Inbound.AddrString(), "outside@remote.test", []string{"info@example.com"}, "主题甲", "正文甲")
	rejectRelay(t, application.Inbound.AddrString())

	user := login(t, ts.URL, "user@example.com", "user123456")
	var list struct {
		Items []struct {
			ID      int64  `json:"id"`
			Subject string `json:"subject"`
			Snippet string `json:"snippet"`
		} `json:"items"`
	}
	apiJSON(t, ts.URL, "GET", "/api/messages?folder=inbox", user.Token, nil, &list)
	if len(list.Items) != 1 || list.Items[0].Subject != "主题甲" || !strings.Contains(list.Items[0].Snippet, "正文甲") {
		t.Fatalf("收件箱不正确: %+v", list.Items)
	}
	var detail struct {
		BodyText string `json:"body_text"`
		IsRead   bool   `json:"is_read"`
	}
	apiJSON(t, ts.URL, "GET", "/api/messages/"+strconv.FormatInt(list.Items[0].ID, 10), user.Token, nil, &detail)
	if !strings.Contains(detail.BodyText, "正文甲") || !detail.IsRead {
		t.Fatalf("读信不正确: %+v", detail)
	}

	status := apiStatus(t, ts.URL, "GET", "/api/admin/domains", user.Token, nil)
	if status != http.StatusForbidden {
		t.Fatalf("普通用户访问管理接口应被拒绝，得到 %d", status)
	}

	apiJSON(t, ts.URL, "POST", "/api/send", admin.Token, map[string]any{
		"to":      []string{"friend@remote.test"},
		"subject": "发出去",
		"text":    "外发正文",
		"bcc":     []string{"hidden@remote.test"},
	}, nil)
	application.Deliver.PumpOnce(context.Background())
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && got.Len() < 2 {
		time.Sleep(30 * time.Millisecond)
	}
	body := decodeCaptured(got.String())
	if !strings.Contains(body, "外发正文") || !strings.Contains(body, "friend@remote.test") {
		t.Fatalf("中继没有收到邮件: %s", got.String())
	}
	if strings.Contains(body, "hidden@remote.test") {
		t.Fatal("密送地址不应出现在信头")
	}
}

func TestGuards(t *testing.T) {
	store.HashCost = bcrypt.MinCost
	sinkAddr, _ := startRejectSink(t)
	host, portText, _ := net.SplitHostPort(sinkAddr)
	port, _ := strconv.Atoi(portText)
	tlsOff := false
	dir := t.TempDir()
	cfg := &config.Config{
		HTTPListen:        "127.0.0.1:0",
		SMTPListen:        "127.0.0.1:0",
		SubmissionListen:  "127.0.0.1:0",
		Hostname:          "mail.example.com",
		DataDir:           dir,
		WebDir:            filepath.Join(dir, "missing-web"),
		MaxMessageBytes:   5 << 20,
		AllowInsecureAuth: true,
		AdminEmail:        "admin@example.com",
		AdminPassword:     "admin123456",
		AdminName:         "管理员",
		RelayHost:         host,
		RelayPort:         port,
		RelayTLS:          &tlsOff,
		DKIMSelector:      "mail",
		OutboundPerHour:   1,
	}
	application, err := app.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = application.Close() })
	if err := application.Inbound.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = application.Inbound.Serve() }()
	ts := httptest.NewServer(application.Handler)
	t.Cleanup(ts.Close)
	admin := login(t, ts.URL, "admin@example.com", "admin123456")

	rejectLocalSender(t, application.Inbound.AddrString())

	apiJSON(t, ts.URL, "POST", "/api/send", admin.Token, map[string]any{
		"to":      []string{"admin@example.com"},
		"subject": "带附件",
		"text":    "见附件",
		"attachments": []map[string]string{{
			"filename":     "note.txt",
			"content_type": "text/plain",
			"data":         base64.StdEncoding.EncodeToString([]byte("附件内容")),
		}},
	}, nil)
	var inbox struct {
		Items []struct {
			ID      int64  `json:"id"`
			Subject string `json:"subject"`
		} `json:"items"`
	}
	apiJSON(t, ts.URL, "GET", "/api/messages?folder=inbox", admin.Token, nil, &inbox)
	var attached int64
	for _, item := range inbox.Items {
		if item.Subject == "带附件" {
			attached = item.ID
		}
	}
	if attached == 0 {
		t.Fatalf("没有找到带附件的信: %+v", inbox.Items)
	}
	_, raw := doAPI(t, ts.URL, "GET", "/api/messages/"+strconv.FormatInt(attached, 10)+"/attachments/0", admin.Token, nil)
	if !strings.Contains(string(raw), "附件内容") {
		t.Fatalf("附件内容不对: %q", raw)
	}

	apiJSON(t, ts.URL, "POST", "/api/blocks", admin.Token, map[string]string{"address": "spammer@remote.test"}, nil)
	smtpSend(t, application.Inbound.AddrString(), "spammer@remote.test", []string{"admin@example.com"}, "垃圾", "请退订")
	var spam struct {
		Items []struct {
			Subject string `json:"subject"`
		} `json:"items"`
	}
	apiJSON(t, ts.URL, "GET", "/api/messages?folder=spam", admin.Token, nil, &spam)
	if len(spam.Items) != 1 || spam.Items[0].Subject != "垃圾" {
		t.Fatalf("拒收没有进垃圾邮件: %+v", spam.Items)
	}

	status := apiStatus(t, ts.URL, "POST", "/api/send", admin.Token, map[string]any{
		"to":      []string{"gone@remote.test"},
		"subject": "送不到",
		"text":    "正文",
	})
	if status >= 300 {
		t.Fatalf("第一封外发应进入队列，得到 %d", status)
	}
	application.Deliver.PumpOnce(context.Background())
	apiJSON(t, ts.URL, "GET", "/api/messages?folder=inbox", admin.Token, nil, &inbox)
	foundBounce := false
	for _, item := range inbox.Items {
		if strings.Contains(item.Subject, "退信") {
			foundBounce = true
		}
	}
	if !foundBounce {
		t.Fatalf("永久失败后没有退信: %+v", inbox.Items)
	}
	status, body := doAPI(t, ts.URL, "POST", "/api/send", admin.Token, map[string]any{
		"to":      []string{"another@remote.test"},
		"subject": "第二封",
		"text":    "超过限额",
	})
	if status < 400 || !strings.Contains(string(body), "太多") {
		t.Fatalf("超过每小时限额应被拒绝，得到 %d %s", status, body)
	}
}

type session struct {
	Token string
}

func login(t *testing.T, base, email, password string) session {
	t.Helper()
	var out struct {
		Token string `json:"token"`
	}
	apiJSON(t, base, "POST", "/api/login", "", map[string]string{"email": email, "password": password}, &out)
	if out.Token == "" {
		t.Fatal("没有返回 token")
	}
	return session{Token: out.Token}
}

func domainID(t *testing.T, base, token string) int64 {
	t.Helper()
	var out struct {
		Items []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
	}
	apiJSON(t, base, "GET", "/api/admin/domains", token, nil, &out)
	for _, item := range out.Items {
		if item.Name == "example.com" {
			return item.ID
		}
	}
	t.Fatal("没有找到 example.com")
	return 0
}

func apiJSON(t *testing.T, base, method, path, token string, body any, dst any) {
	t.Helper()
	status, raw := doAPI(t, base, method, path, token, body)
	if status >= 300 {
		t.Fatalf("%s %s -> %d %s", method, path, status, raw)
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			t.Fatal(err)
		}
	}
}

func apiStatus(t *testing.T, base, method, path, token string, body any) int {
	t.Helper()
	status, _ := doAPI(t, base, method, path, token, body)
	return status
}

func doAPI(t *testing.T, base, method, path, token string, body any, mailboxID ...int64) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if len(mailboxID) > 0 {
		req.Header.Set("X-Mailbox-ID", strconv.FormatInt(mailboxID[0], 10))
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, raw
}

func smtpSend(t *testing.T, addr, from string, to []string, subject, text string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	readCode(t, r, 220)
	sendLine(t, conn, "EHLO client.test")
	readCode(t, r, 250)
	sendLine(t, conn, "MAIL FROM:<"+from+">")
	readCode(t, r, 250)
	for _, rcpt := range to {
		sendLine(t, conn, "RCPT TO:<"+rcpt+">")
		readCode(t, r, 250)
	}
	sendLine(t, conn, "DATA")
	readCode(t, r, 354)
	payload := "From: " + from + "\r\nTo: " + strings.Join(to, ", ") + "\r\nSubject: " + subject + "\r\n\r\n" + text + "\r\n.\r\n"
	if _, err := io.WriteString(conn, payload); err != nil {
		t.Fatal(err)
	}
	readCode(t, r, 250)
	sendLine(t, conn, "QUIT")
}

func rejectRelay(t *testing.T, addr string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	readCode(t, r, 220)
	sendLine(t, conn, "EHLO evil.test")
	readCode(t, r, 250)
	sendLine(t, conn, "MAIL FROM:<spam@evil.test>")
	readCode(t, r, 250)
	sendLine(t, conn, "RCPT TO:<victim@remote.test>")
	code := readCode(t, r, 550)
	if code != 550 {
		t.Fatalf("开放中继应被拒绝，得到 %d", code)
	}
}

func sendLine(t *testing.T, conn net.Conn, line string) {
	t.Helper()
	if _, err := io.WriteString(conn, line+"\r\n"); err != nil {
		t.Fatal(err)
	}
}

func readCode(t *testing.T, r *bufio.Reader, expect int) int {
	t.Helper()
	var code int
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if len(line) < 3 {
			t.Fatalf("响应过短: %q", line)
		}
		code, err = strconv.Atoi(line[:3])
		if err != nil {
			t.Fatal(err)
		}
		if len(line) < 4 || line[3] != '-' {
			break
		}
	}
	if expect != 0 && code != expect {
		t.Fatalf("期望 %d，得到 %d", expect, code)
	}
	return code
}

type capture struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (c *capture) Write(p []byte) {
	c.mu.Lock()
	c.b.Write(p)
	c.mu.Unlock()
}

func (c *capture) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.Len()
}

func (c *capture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.String()
}

func decodeCaptured(s string) string {
	var b strings.Builder
	b.WriteString(s)
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.Contains(line, " ") {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(line)
		if err == nil && len(raw) > 0 {
			b.Write(raw)
		}
	}
	return b.String()
}

func rejectLocalSender(t *testing.T, addr string) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)
	readCode(t, r, 220)
	sendLine(t, conn, "EHLO client.test")
	readCode(t, r, 250)
	sendLine(t, conn, "MAIL FROM:<admin@example.com>")
	code := readCode(t, r, 550)
	if code != 550 {
		t.Fatalf("收信端口冒充本域发件人应被拒绝，得到 %d", code)
	}
}

func startRejectSink(t *testing.T) (string, *capture) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	got := &capture{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				r := bufio.NewReader(conn)
				w := bufio.NewWriter(conn)
				_, _ = w.WriteString("220 sink\r\n")
				_ = w.Flush()
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					upper := strings.ToUpper(line)
					switch {
					case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
						_, _ = w.WriteString("250-sink\r\n250 OK\r\n")
					case strings.HasPrefix(upper, "RCPT"):
						_, _ = w.WriteString("550 5.1.1 user unknown\r\n")
					case strings.HasPrefix(upper, "QUIT"):
						_, _ = w.WriteString("221 bye\r\n")
						_ = w.Flush()
						return
					default:
						_, _ = w.WriteString("250 ok\r\n")
					}
					_ = w.Flush()
				}
			}(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().String(), got
}

func startSink(t *testing.T) (string, *capture) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	got := &capture{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				r := bufio.NewReader(conn)
				w := bufio.NewWriter(conn)
				_, _ = w.WriteString("220 sink\r\n")
				_ = w.Flush()
				inData := false
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if inData {
						if strings.TrimRight(line, "\r\n") == "." {
							inData = false
							_, _ = w.WriteString("250 ok\r\n")
							_ = w.Flush()
							continue
						}
						got.Write([]byte(line))
						continue
					}
					upper := strings.ToUpper(line)
					switch {
					case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
						_, _ = w.WriteString("250-sink\r\n250 OK\r\n")
					case strings.HasPrefix(upper, "DATA"):
						inData = true
						_, _ = w.WriteString("354 go\r\n")
					case strings.HasPrefix(upper, "QUIT"):
						_, _ = w.WriteString("221 bye\r\n")
						_ = w.Flush()
						return
					default:
						_, _ = w.WriteString("250 ok\r\n")
					}
					_ = w.Flush()
				}
			}(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().String(), got
}
