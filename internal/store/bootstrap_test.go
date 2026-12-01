package store

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBootstrapAdminRetryAndRestart(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	path := filepath.Join(dir, InitialPasswordFile)
	// A credential write failure must leave a fresh database retryable.
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	const email = "admin@example.com"
	if _, _, err := s.BootstrapAdmin(email, "", ""); err == nil {
		t.Fatal("expected credential write to fail")
	}
	if _, err := s.GetMailboxByEmail(email); !errors.Is(err, ErrNotFound) {
		t.Fatalf("found an account without credentials: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if created, _, err := s.BootstrapAdmin(email, "", ""); err != nil || !created {
		t.Fatalf("bootstrap created=%v err=%v", created, err)
	}
	password, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatalf("initial credentials mode is %o", info.Mode().Perm())
	}
	if _, err := s.Authenticate(email, strings.TrimSpace(string(password))); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if created, _, err := s.BootstrapAdmin("second@example.com", "", ""); created || err != nil {
		t.Fatalf("bootstrap after email change created=%v err=%v", created, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("second bootstrap recreated password file")
	}
}
