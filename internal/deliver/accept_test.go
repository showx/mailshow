package deliver

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"mailshow/internal/config"
	"mailshow/internal/store"
)

func TestAcceptCommitsAllRecipients(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	domain, err := st.CreateDomain("example.test")
	if err != nil {
		t.Fatal(err)
	}
	newBox := func(local string, quota int64) *store.Mailbox {
		t.Helper()
		box, err := st.CreateMailbox(domain.ID, local, local, "test-pass", false, quota)
		if err != nil {
			t.Fatal(err)
		}
		return box
	}
	user := newBox("sender", 0)
	okBox := newBox("ok", 0)
	full := newBox("full", 1)
	inactive, err := st.CreateDomain("disabled.test")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetDomainActive(inactive.ID, false); err != nil {
		t.Fatal(err)
	}
	svc := New(&config.Config{MaxMessageBytes: 1 << 20, OutboundPerHour: 1}, st, nil)
	in := Input{
		Submission: true, User: user, MailFrom: user.Email,
		Raw: []byte("From: sender@example.test\r\nSubject: hello\r\n\r\nbody\r\n"),
	}
	draft, err := st.SaveDraft(user.ID, 0, store.NewMessage{Text: "body"})
	if err != nil {
		t.Fatal(err)
	}
	in.DraftID = draft
	remote := "friend@remote.test"
	for _, tc := range []struct {
		rcpt string
		code int
	}{
		{full.Email, 452}, {"missing@example.test", 550}, {"friend@disabled.test", 550},
	} {
		in.Recipients = []string{okBox.Email, remote, tc.rcpt}
		err := svc.Accept(in)
		var smtp *SMTPError
		if !errors.As(err, &smtp) || smtp.Code != tc.code || !strings.Contains(smtp.Public, tc.rcpt) {
			t.Fatalf("recipient %s: got %v", tc.rcpt, err)
		}
		stats, err := st.Stats()
		if err != nil || stats.Messages != 1 || stats.QueuePending != 0 {
			t.Fatalf("partial delivery: %+v, %v", stats, err)
		}
		if _, err := st.GetMessage(user.ID, draft); err != nil {
			t.Fatalf("draft lost: %v", err)
		}
		files, err := filepath.Glob(filepath.Join(dir, "raw", "*", "*", "*.eml"))
		if err != nil || len(files) != 0 {
			t.Fatalf("unreferenced raw files: %v, %v", files, err)
		}
	}
	// Direct recipients and alias targets converge on a single copy and queue row.
	if _, err := st.CreateAlias(domain.ID, "team", []string{okBox.Email, remote}); err != nil {
		t.Fatal(err)
	}
	in.Recipients = []string{okBox.Email, remote, "team@example.test"}
	first, second := concurrentSubmissions(svc, in)
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, store.ErrNotFound) {
		t.Fatalf("expected one success and one consumed draft: %v, %v", first, second)
	}
	in.DraftID = 0
	if err := svc.Accept(in); err == nil {
		t.Fatal("hourly limit allowed a second send")
	}
	stats, err := st.Stats()
	if err != nil || stats.Messages != 2 || stats.QueuePending != 1 {
		t.Fatalf("expected one inbox copy, one sent copy and one job: %+v, %v", stats, err)
	}
}

func TestAcceptConcurrentMailboxQuota(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	domain, err := st.CreateDomain("example.test")
	if err != nil {
		t.Fatal(err)
	}
	sender, err := st.CreateMailbox(domain.ID, "sender", "", "test-pass", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("From: sender@example.test\r\n\r\nbody\r\n")
	target, err := st.CreateMailbox(domain.ID, "one", "", "test-pass", false, int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	svc := New(&config.Config{MaxMessageBytes: 1 << 20}, st, nil)
	in := Input{Submission: true, User: sender, MailFrom: sender.Email, Recipients: []string{target.Email}, Raw: raw}
	first, second := concurrentSubmissions(svc, in)
	if first != nil {
		first, second = second, first
	}
	var smtp *SMTPError
	if first != nil || !errors.As(second, &smtp) || smtp.Code != 452 {
		t.Fatalf("expected one success and one over quota: %v, %v", first, second)
	}
}

func concurrentSubmissions(svc *Service, in Input) (error, error) {
	results := make(chan error, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			results <- svc.Accept(in)
		}()
	}
	close(start)
	return <-results, <-results
}
