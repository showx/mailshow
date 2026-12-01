package mailutil

import (
	"fmt"
	"strings"
	"testing"
)

func TestBuildReplyWithLongReferences(t *testing.T) {
	var ids []string
	for i := 0; i < 70; i++ {
		ids = append(ids, fmt.Sprintf("<message-%d@example.com>", i))
	}
	refs := strings.Join(ids, " ")
	raw, err := Build("mail.example.com", Compose{
		FromAddr: "sender@example.com", To: []string{"user@example.com"},
		InReplyTo: ids[len(ids)-1], References: refs,
	})
	if err != nil {
		t.Fatal(err)
	}
	headers, _, _ := strings.Cut(string(raw), "\r\n\r\n")
	for _, line := range strings.Split(headers, "\r\n") {
		if len(line) > 998 {
			t.Fatalf("overlong header (%d bytes)", len(line))
		}
	}
	if got := Parse(raw).References; got != refs {
		t.Fatalf("reference chain changed: %q", got)
	}
}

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

func TestBuildAttachmentRoundTrip(t *testing.T) {
	raw, err := Build("mail.example.com", Compose{
		FromAddr: "admin@example.com",
		To:       []string{"user@example.com"},
		Subject:  "带附件",
		Text:     "见附件",
		Files: []File{{
			Filename:    "note.txt",
			ContentType: "text/plain",
			Data:        []byte("附件内容"),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	parsed := Parse(raw)
	if !strings.Contains(parsed.Text, "见附件") {
		t.Fatalf("正文丢失: %q", parsed.Text)
	}
	if len(parsed.Attachments) != 1 || parsed.Attachments[0].Filename != "note.txt" {
		t.Fatalf("附件 = %#v", parsed.Attachments)
	}
	_, data, err := ExtractAttachment(raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "附件内容" {
		t.Fatalf("附件内容 = %q", data)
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
