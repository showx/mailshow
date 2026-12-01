package store

import "testing"

func TestUpgradeDraftUsage(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	domain, err := s.CreateDomain("example.test")
	if err != nil {
		t.Fatal(err)
	}
	mb, err := s.CreateMailbox(domain.ID, "user", "User", "test-password", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	const body = "旧草稿"
	const files = `[{"filename":"附件.txt","content_type":"text/plain","data":"dGVzdA=="}]`
	id, err := s.SaveDraft(mb.ID, 0, NewMessage{Text: body, DraftFiles: files})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE messages DROP COLUMN thread_refs;
		UPDATE messages SET size=length(CAST(body_text AS BLOB));
		UPDATE schema_version SET version=5`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	msg, err := upgraded.GetMessage(mb.ID, id)
	if err != nil || msg.Size != int64(len(body)+len(files)) || msg.BodyText != body || msg.References != "" {
		t.Fatalf("upgraded draft = %+v, err = %v", msg, err)
	}
	attachments, err := upgraded.DraftFiles(mb.ID, id)
	if err != nil || len(attachments) != 1 || attachments[0].Data != "dGVzdA==" {
		t.Fatalf("upgraded attachments = %+v, err = %v", attachments, err)
	}
}
