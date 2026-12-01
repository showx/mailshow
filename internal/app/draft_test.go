package app_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"mailshow/internal/app"
	"mailshow/internal/config"
	"mailshow/internal/store"
)

func draftServer(t *testing.T) (*app.App, *httptest.Server, string) {
	t.Helper()
	const addr = "127.0.0.1:0"
	cfg := &config.Config{
		DataDir: t.TempDir(), Hostname: "mail.example.com",
		HTTPListen: addr, SMTPListen: addr, SubmissionListen: addr,
		AdminEmail: "admin@example.com", AdminPassword: "test-password",
	}
	a, err := app.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	server := httptest.NewServer(a.Handler)
	t.Cleanup(server.Close)
	token := login(t, server.URL, cfg.AdminEmail, cfg.AdminPassword).Token
	return a, server, token
}

func TestLongDraftRoundTrip(t *testing.T) {
	a, server, token := draftServer(t)
	body := strings.Repeat("信", 70_000) + "第一版结尾"
	parent := "<first@example.com>"
	refs := parent
	form := map[string]any{"to": []string{a.Config.AdminEmail}, "text": body, "in_reply_to": parent, "references": refs}
	var saved struct{ ID int64 }
	apiJSON(t, server.URL, "POST", "/api/drafts", token, form, &saved)
	id := strconv.FormatInt(saved.ID, 10)
	checkDraft := func() {
		t.Helper()
		var draft store.Message
		apiJSON(t, server.URL, "GET", "/api/messages/"+id, token, nil, &draft)
		if draft.Truncated || draft.BodyText != body {
			t.Fatalf("draft body changed: got %d bytes, want %d, truncated=%v", len(draft.BodyText), len(body), draft.Truncated)
		}
		if draft.InReplyTo != parent || draft.References != refs {
			t.Fatalf("draft reply headers = %q, %q", draft.InReplyTo, draft.References)
		}
	}
	checkDraft()

	body += "第二版结尾"
	parent = "<next@example.com>"
	refs += " " + parent
	form["in_reply_to"], form["references"] = parent, refs
	form["text"] = body
	apiJSON(t, server.URL, "PUT", "/api/drafts/"+id, token, form, nil)
	checkDraft()

	// A rejected submission must leave the saved draft available for editing.
	form["draft_id"] = saved.ID
	form["to"] = []string{"missing@example.com"}
	if status := apiStatus(t, server.URL, "POST", "/api/send", token, form); status < 400 {
		t.Fatalf("invalid recipient accepted: %d", status)
	}
	checkDraft()

	apiJSON(t, server.URL, "POST", "/api/drafts/"+id+"/send", token, nil, nil)
	if status := apiStatus(t, server.URL, "GET", "/api/messages/"+id, token, nil); status != http.StatusNotFound {
		t.Fatalf("draft still accessible after sending: %d", status)
	}
	form["to"] = []string{a.Config.AdminEmail}
	if status := apiStatus(t, server.URL, "POST", "/api/send", token, form); status < 400 {
		t.Fatalf("stale draft submission accepted: %d", status)
	}
	var inbox struct{ Items []store.Message }
	apiJSON(t, server.URL, "GET", "/api/messages?folder=inbox", token, nil, &inbox)
	if len(inbox.Items) != 1 {
		t.Fatalf("got %d messages, want one delivery", len(inbox.Items))
	}
	status, raw := doAPI(t, server.URL, "GET", "/api/messages/"+strconv.FormatInt(inbox.Items[0].ID, 10)+"/raw", token, nil)
	if status != http.StatusOK || !strings.Contains(decodeCaptured(string(raw)), body) {
		t.Fatal("delivered raw message is missing the full draft body")
	}
	if !strings.Contains(string(raw), "In-Reply-To: "+parent+"\r\n") || !strings.Contains(string(raw), "References: "+refs+"\r\n") {
		t.Fatal("sent draft lost its reply headers")
	}
}

func TestDraftAttachmentQuota(t *testing.T) {
	a, server, token := draftServer(t)
	mb, err := a.Store.GetMailboxByEmail(a.Config.AdminEmail)
	if err != nil {
		t.Fatal(err)
	}
	quota := int64(2000)
	if _, err := a.Store.UpdateMailbox(mb.ID, store.MailboxPatch{QuotaBytes: &quota}); err != nil {
		t.Fatal(err)
	}
	file := map[string]string{"filename": "sample.txt", "data": base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", 1200)))}
	form := map[string]any{"text": "first", "attachments": []map[string]string{file}}
	var saved struct{ ID int64 }
	apiJSON(t, server.URL, "POST", "/api/drafts", token, form, &saved)
	path := "/api/drafts/" + strconv.FormatInt(saved.ID, 10)
	form["text"] = "updated"
	apiJSON(t, server.URL, "PUT", path, token, form, nil)
	if used, err := a.Store.Usage(mb.ID); err != nil || used < 1207 || used > quota {
		t.Fatalf("unexpected draft usage %d: %v", used, err)
	}
	if status := apiStatus(t, server.URL, "POST", "/api/drafts", token, form); status != http.StatusInsufficientStorage {
		t.Fatalf("second draft returned %d", status)
	}
	form["text"] = strings.Repeat("a", 1800)
	if status := apiStatus(t, server.URL, "PUT", path, token, form); status != http.StatusInsufficientStorage {
		t.Fatalf("oversized edit returned %d", status)
	}
	msg, err := a.Store.GetMessage(mb.ID, saved.ID)
	if err != nil || msg.BodyText != "updated" {
		t.Fatalf("failed edit changed the draft: %v, %v", msg, err)
	}
}
