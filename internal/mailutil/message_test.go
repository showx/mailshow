package mailutil

import (
	"strings"
	"testing"
)

func TestBuildAndParseRoundTrip(t *testing.T) {
	raw, err := Build("mail.example.com", Compose{
		FromName: "管理员",
		FromAddr: "admin@example.com",
		To:       []string{"user@example.com"},
		Cc:       []string{"cc@example.com"},
		Bcc:      []string{"bcc@example.com"},
		Subject:  "你好\r\nBcc: evil@example.net",
		Text:     "第一行\n第二行",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "Bcc:") {
		t.Fatal("密送和换行注入不应该出现在信头")
	}
	if strings.Contains(string(raw), "evil@example.net") {
		t.Fatal("主题里的注入地址不应该成为信头")
	}
	parsed := Parse(raw)
	if parsed.Subject != "你好 Bcc: evil@example.net" {
		t.Fatalf("subject = %q", parsed.Subject)
	}
	if parsed.FromAddr != "admin@example.com" || parsed.FromName != "管理员" {
		t.Fatalf("from = %s %s", parsed.FromName, parsed.FromAddr)
	}
	if len(parsed.To) != 1 || parsed.To[0] != "user@example.com" {
		t.Fatalf("to = %#v", parsed.To)
	}
	if !strings.Contains(parsed.Text, "第一行") || !strings.Contains(parsed.Text, "第二行") {
		t.Fatalf("text = %q", parsed.Text)
	}
	if strings.Contains(strings.ToLower(parsed.HTML), "<script") {
		t.Fatal("生成的 html 不应包含脚本")
	}
}

func TestSanitizeHTML(t *testing.T) {
	out := SanitizeHTML(`<p>你好</p><script>alert(1)</script><a href="javascript:alert(1)">点</a><a href="https://example.com">站</a>`)
	if strings.Contains(strings.ToLower(out), "script") || strings.Contains(strings.ToLower(out), "javascript:") {
		t.Fatalf("危险内容未被去掉: %s", out)
	}
	if !strings.Contains(out, "你好") || !strings.Contains(out, "https://example.com") {
		t.Fatalf("安全内容被误删: %s", out)
	}
}

func TestCanonicalEmail(t *testing.T) {
	got, err := CanonicalEmail("  <User+Tag@Example.COM> ")
	if err != nil || got != "user+tag@example.com" {
		t.Fatalf("got %s %v", got, err)
	}
	if _, err := CanonicalEmail("bad"); err == nil {
		t.Fatal("非法地址应被拒绝")
	}
	if !ValidDomain("localhost") || ValidDomain("-bad.com") {
		t.Fatal("域名校验不正确")
	}
}
