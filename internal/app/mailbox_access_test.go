package app_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"mailshow/internal/app"
	"mailshow/internal/config"
	"mailshow/internal/store"
)

func TestDelegatedMailboxHTTP(t *testing.T) {
	const listen = "127.0.0.1:0"
	const primary = "shared@example.com"
	const password = "test-password"
	const remote = "recipient@remote.test"
	relay, _ := startRejectSink(t)
	host, portText, _ := net.SplitHostPort(relay)
	port, _ := strconv.Atoi(portText)
	noTLS := false
	a, err := app.Open(&config.Config{
		DataDir: t.TempDir(), Hostname: "mail.example.com", AdminEmail: primary, AdminPassword: password,
		HTTPListen: listen, SMTPListen: listen, SubmissionListen: listen,
		RelayHost: host, RelayPort: port, RelayTLS: &noTLS, OutboundPerHour: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	if err := a.Inbound.Listen(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = a.Inbound.Serve() }()
	server := httptest.NewServer(a.Handler)
	t.Cleanup(server.Close)
	base := server.URL
	admin := login(t, base, primary, password).Token
	var owner, actor store.Mailbox
	apiJSON(t, base, "GET", "/api/me", admin, nil, &owner)
	domain := domainID(t, base, admin)
	apiJSON(t, base, "POST", "/api/admin/mailboxes", admin, map[string]any{
		"domain_id": domain, "local_part": "delegate", "password": password,
	}, &actor)
	token := login(t, base, actor.Email, password).Token
	access := "/api/admin/mailboxes/" + strconv.FormatInt(actor.ID, 10) + "/access"
	setAccess := func(ids ...int64) {
		t.Helper()
		apiJSON(t, base, "PUT", access, admin, map[string]any{"mailbox_ids": append([]int64{}, ids...)}, nil)
	}
	// All selected-mailbox operations use the delegate's original login token.
	selected := func(method, path string, body any, want int, dst any) string {
		t.Helper()
		status, data := doAPI(t, base, method, path, token, body, owner.ID)
		if status != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, status, want, data)
		}
		if dst != nil {
			if err := json.Unmarshal(data, dst); err != nil {
				t.Fatal(err)
			}
		}
		return string(data)
	}
	checkChoices := func(ids ...int64) {
		t.Helper()
		var response struct{ Items []store.Mailbox }
		apiJSON(t, base, "GET", "/api/mailboxes", token, nil, &response)
		var got []int64
		for _, item := range response.Items {
			got = append(got, item.ID)
		}
		if !slices.Equal(got, ids) {
			t.Fatalf("mailboxes = %v, want %v", got, ids)
		}
	}
	checkChoices(actor.ID)
	selected("GET", "/api/folders", nil, http.StatusForbidden, nil)
	setAccess(owner.ID)
	checkChoices(actor.ID, owner.ID)
	selected("GET", "/api/folders", nil, http.StatusOK, nil)
	selected("PATCH", "/api/me", map[string]string{"display_name": "renamed"}, http.StatusForbidden, nil)
	selected("PUT", "/api/preferences", map[string]string{"signature": "test"}, http.StatusForbidden, nil)
	selected("GET", "/api/admin/overview", nil, http.StatusForbidden, nil)
	apiJSON(t, base, "PATCH", "/api/me", token, map[string]string{"display_name": "delegate name"}, &actor)
	if actor.IsAdmin || actor.Email != "delegate@example.com" || actor.DisplayName != "delegate name" {
		t.Fatalf("unexpected login identity after selecting mailbox: %+v", actor)
	}

	var alias store.Alias
	for _, name := range []string{"first", "second"} {
		apiJSON(t, base, "POST", "/api/admin/aliases", admin, map[string]any{
			"domain_id": domain, "source": name, "destinations": []string{primary}, "send_as": true,
		}, &alias)
	}
	first, second := "first@example.com", "second@example.com"
	var choices struct{ Items []string }
	selected("GET", "/api/senders", nil, http.StatusOK, &choices)
	if !slices.Equal(choices.Items, []string{primary, first, second}) {
		t.Fatalf("available senders: %v", choices.Items)
	}
	smtpSend(t, a.Inbound.AddrString(), "incoming@remote.test", []string{first, second}, "inbound aliases", "both addresses")
	list := func(folder string) []store.Message {
		t.Helper()
		var response struct{ Items []store.Message }
		selected("GET", "/api/messages?folder="+folder, nil, http.StatusOK, &response)
		return response.Items
	}
	inbox := list("inbox")
	if len(inbox) != 1 || inbox[0].Subject != "inbound aliases" {
		t.Fatalf("expected one shared inbox copy: %+v", inbox)
	}

	form := map[string]any{"from_addr": second, "to": []string{remote}, "subject": "shared reply", "text": "reply",
		"attachments": []map[string]string{{"filename": "note.txt", "content_type": "text/plain",
			"data": base64.StdEncoding.EncodeToString([]byte("shared attachment"))}},
	}
	var saved struct{ ID int64 }
	selected("POST", "/api/drafts", form, http.StatusOK, &saved)
	draftID := strconv.FormatInt(saved.ID, 10)
	var draft store.Message
	selected("GET", "/api/messages/"+draftID, nil, http.StatusOK, &draft)
	if draft.FromAddr != second || len(draft.Files) != 1 {
		t.Fatalf("reopened draft did not retain sender and attachment: %+v", draft)
	}
	selected("POST", "/api/drafts/"+draftID+"/send", nil, http.StatusOK, nil)
	if len(list("drafts")) != 0 {
		t.Fatal("sent draft still visible")
	}
	sent := list("sent")
	if len(sent) != 1 || sent[0].FromAddr != second || !strings.Contains(sent[0].AuthSummary, actor.Email) {
		t.Fatalf("unexpected sent copy: %+v", sent)
	}
	path := "/api/messages/" + strconv.FormatInt(sent[0].ID, 10)
	raw := selected("GET", path+"/raw", nil, http.StatusOK, nil)
	if !strings.Contains(raw, second) || selected("GET", path+"/attachments/0", nil, http.StatusOK, nil) != "shared attachment" {
		t.Fatal("selected mailbox did not return the original message and attachment")
	}
	for _, suffix := range []string{"", "/raw", "/attachments/0"} {
		if status := apiStatus(t, base, "GET", path+suffix, token, nil); status != http.StatusNotFound {
			t.Fatalf("shared message visible in personal mailbox at %s: %d", path+suffix, status)
		}
	}
	var queue struct{ Items []store.QueueItem }
	apiJSON(t, base, "GET", "/api/admin/queue", admin, nil, &queue)
	if len(queue.Items) != 1 || queue.Items[0].MailFrom != primary || queue.Items[0].RcptTo != remote {
		t.Fatalf("wrong return path: %+v", queue.Items)
	}
	form["from_addr"] = first
	if body := selected("POST", "/api/send", form, http.StatusBadRequest, nil); !strings.Contains(body, "太多") {
		t.Fatalf("second alias should share the mailbox rate limit: %s", body)
	}
	a.Deliver.PumpOnce(context.Background())
	inbox = list("inbox")
	if len(inbox) != 2 || inbox[0].ToAddrs != primary || !strings.Contains(inbox[0].Subject, remote) {
		t.Fatalf("missing bounce in the selected mailbox: %+v", inbox)
	}
	for _, folder := range []string{"inbox", "sent", "drafts"} {
		var personal struct{ Items []store.Message }
		apiJSON(t, base, "GET", "/api/messages?folder="+folder, token, nil, &personal)
		if len(personal.Items) != 0 {
			t.Fatalf("unexpected personal %s messages: %+v", folder, personal.Items)
		}
	}

	// An already saved draft must also lose the right to use a revoked alias.
	form["from_addr"], form["to"] = second, []string{primary}
	selected("POST", "/api/drafts", form, http.StatusOK, &saved)
	apiJSON(t, base, "PATCH", "/api/admin/aliases/"+strconv.FormatInt(alias.ID, 10), admin, map[string]bool{"send_as": false}, nil)
	selected("GET", "/api/senders", nil, http.StatusOK, &choices)
	if !slices.Equal(choices.Items, []string{primary, first}) {
		t.Fatalf("revoked sender is still selectable: %v", choices.Items)
	}
	selected("POST", "/api/drafts/"+strconv.FormatInt(saved.ID, 10)+"/send", nil, http.StatusForbidden, nil)
	if len(list("drafts")) != 1 || len(list("sent")) != 1 {
		t.Fatal("rejecting the revoked sender changed the saved draft or sent folder")
	}
	setAccess()
	checkChoices(actor.ID)
	selected("GET", "/api/messages?folder=inbox", nil, http.StatusForbidden, nil)
	selected("GET", path+"/attachments/0", nil, http.StatusForbidden, nil)
	form["from_addr"] = first
	selected("POST", "/api/send", form, http.StatusForbidden, nil)
}
