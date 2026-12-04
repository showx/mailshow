package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"mailshow/internal/store"
)

func TestAdminInbox(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("data_dir: ./data\n"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	domain, err := st.CreateDomain("office.test")
	if err != nil {
		t.Fatal(err)
	}
	createBox := func(local string) *store.Mailbox {
		t.Helper()
		box, err := st.CreateMailbox(domain.ID, local, local, "password-for-tests", false, 0)
		if err != nil {
			t.Fatal(err)
		}
		return box
	}
	sales, support := createBox("sales"), createBox("support")
	add := func(box *store.Mailbox, folder, subject, body string) string {
		t.Helper()
		id, err := st.AddMessage(store.NewMessage{
			MailboxID: box.ID, Folder: folder, FromAddr: "sender@example.org",
			ToAddrs: box.Email, Subject: subject, Text: body,
		})
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(id, 10)
	}
	oldID := add(sales, "inbox", "oldest-message", "earlier body")
	for i := 0; i < 19; i++ {
		add(sales, "inbox", fmt.Sprintf("middle-%02d", i), "text")
	}
	latestID := add(sales, "inbox", "newest-message\x1b[31m", "first line\r\nsecond line\x07")
	spamID := add(sales, "spam", "spam-message", "spam body")
	otherID := add(support, "inbox", "other-mailbox", "private body")

	command := func(args ...string) (string, error) {
		t.Helper()
		f, err := os.CreateTemp(dir, "stdout-*")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		prev := os.Stdout
		os.Stdout = f
		defer func() { os.Stdout = prev }()
		runErr := run(append([]string{"admin", "-config", configPath, "inbox"}, args...))
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		output, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		return string(output), runErr
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := command(args...)
		if err != nil {
			t.Fatalf("inbox %v: %v", args, err)
		}
		if strings.ContainsAny(out, "\x1b\x07") {
			t.Fatalf("inbox %v printed terminal controls: %q", args, out)
		}
		return out
	}
	list := must(sales.Email)
	newest, middle := strings.Index(list, "newest-message"), strings.Index(list, "middle-18")
	if newest == -1 || newest >= middle || strings.Count(list, "middle-") != 19 ||
		strings.Contains(list, "oldest-message") || strings.Contains(list, "spam-message") || strings.Contains(list, "other-mailbox") {
		t.Fatalf("unexpected first page: %q", list)
	}
	if next := must("-offset", "20", sales.Email); !strings.Contains(next, "oldest-message") || strings.Contains(next, "middle-") {
		t.Fatalf("unexpected second page: %q", next)
	}
	for _, selector := range []string{"latest", latestID} {
		if detail := must(sales.Email, selector); !strings.Contains(detail, "first line\nsecond line") || !strings.Contains(detail, "sender@example.org") {
			t.Fatalf("unexpected message detail: %q", detail)
		}
	}
	if detail := must(sales.Email, oldID); !strings.Contains(detail, "earlier body") {
		t.Fatalf("unexpected older message: %q", detail)
	}
	if detail := must("-folder", "spam", sales.Email, "latest"); !strings.Contains(detail, "spam body") {
		t.Fatalf("unexpected latest spam: %q", detail)
	}
	for _, args := range [][]string{
		{sales.Email, otherID}, {sales.Email, spamID}, {"-folder", "spam", sales.Email, latestID},
		{sales.Email, "0"}, {"absent@office.test"}, {"-offset", "-1", sales.Email},
	} {
		if out, err := command(args...); err == nil || strings.Contains(out, "private body") {
			t.Fatalf("inbox %v: output %q, err %v", args, out, err)
		}
	}
	id, _ := strconv.ParseInt(latestID, 10, 64)
	msg, err := st.GetMessage(sales.ID, id)
	if err != nil || msg.IsRead {
		t.Fatalf("admin inspection changed unread state: message=%+v, err=%v", msg, err)
	}
}
