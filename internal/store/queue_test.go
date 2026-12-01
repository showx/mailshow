package store

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSentHistoryReleasesLegacyAndSharedFiles(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := s.WriteRaw([]byte("shared"))
	if err != nil {
		t.Fatal(err)
	}
	single, err := s.WriteRaw([]byte("single"))
	if err != nil {
		t.Fatal(err)
	}
	const sender = "sender@example.test"
	for i, path := range []string{single, shared, shared} {
		if err := s.Enqueue(sender, fmt.Sprintf("user%d@remote.test", i), path); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE queue SET status='sent' WHERE id<=2;
		ALTER TABLE messages DROP COLUMN thread_refs;
		UPDATE schema_version SET version=3;
		DROP INDEX idx_queue_raw; DROP INDEX idx_queue_sender_time`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.ReadRaw(single); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreferenced legacy file: %v", err)
	}
	if _, err := s.ReadRaw(shared); err != nil {
		t.Fatalf("pending delivery lost its raw file: %v", err)
	}
	if _, _, err := s.BootstrapAdmin(sender, "password123", "sender"); err != nil {
		t.Fatal(err)
	}
	box, err := s.GetMailboxByEmail(sender)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.AddMessage(NewMessage{MailboxID: box.ID, Folder: "trash", RawPath: shared})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkQueueSent(3); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadRaw(shared); err != nil {
		t.Fatalf("mailbox lost its raw file: %v", err)
	}
	if err := s.DeleteMessage(box.ID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadRaw(shared); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("last reference was released: %v", err)
	}
	count, err := s.CountOutboundSince(sender, time.Now().Add(-time.Hour))
	if err != nil || count != 3 {
		t.Fatalf("outbound history count = %d, err = %v", count, err)
	}
	items, err := s.ListQueue(10)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Status != "sent" || item.RawPath != "" {
			t.Fatalf("unexpected completed row: %+v", item)
		}
	}
}

func TestRawCleanupAbortsOnLookupFailure(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path, err := s.WriteRaw([]byte("keep"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE messages RENAME TO unavailable_messages`); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveRawIfUnused(path); err == nil {
		t.Fatal("expected a reference lookup failure")
	}
	if _, err := s.ReadRaw(path); err != nil {
		t.Fatal(err)
	}
}

func TestClaimDueSharesSlotsAcrossDomainBacklog(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i := 0; i < 30; i++ {
		if err := s.Enqueue("from@local.test", fmt.Sprintf("user%d@a.test", i), "raw"); err != nil {
			t.Fatal(err)
		}
	}
	for _, to := range []string{"x@b.test", "y@c.test"} {
		if err := s.Enqueue("from@local.test", to, "raw"); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.ClaimDue(4, 2)
	if err != nil {
		t.Fatal(err)
	}
	counts := make(map[string]int)
	for _, item := range items {
		_, domain, _ := strings.Cut(item.RcptTo, "@")
		counts[domain]++
	}
	if counts["a.test"] != 2 || counts["b.test"] != 1 || counts["c.test"] != 1 {
		t.Fatalf("unexpected per-domain claims: %v", counts)
	}
	if items, err = s.ClaimDue(1, 2); err != nil || len(items) != 0 {
		t.Fatalf("domain already at capacity: %v, %v", items, err)
	}
}
