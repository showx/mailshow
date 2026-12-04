package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mailshow/internal/store"
)

func TestLocalAdministration(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("data_dir: ./data\nhttp_listen: ''\n"), 0600); err != nil {
		t.Fatal(err)
	}
	admin := func(args ...string) error {
		return run(append([]string{"admin", "-config", path}, args...))
	}
	if err := admin("status"); err == nil {
		t.Fatal("management silently initialized a new store")
	}
	data := filepath.Join(dir, "data")
	if _, err := os.Stat(data); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("management created files: %v", err)
	}
	// Keep the service's connection open while executing commands through the CLI.
	live, err := store.Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if _, _, err := live.BootstrapAdmin("admin@localhost", "initial-test-password", "管理员"); err != nil {
		t.Fatal(err)
	}
	must := func(args ...string) {
		t.Helper()
		if err := admin(args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	must("domain", "add", "office.test")
	password := "local test password"
	setPasswordInput(t, password)
	must("mailbox", "add", "-quota-mb", "5", "sales@office.test")
	box, err := live.Authenticate("sales@office.test", password)
	if err != nil || box.QuotaBytes != 5<<20 {
		t.Fatalf("mailbox creation: %v, %v", box != nil, err)
	}
	must("access", "set", "admin@localhost", box.Email)
	must("alias", "add", "-send-as", "orders@office.test", box.Email)
	senders, err := live.SenderAliases(box.ID)
	if err != nil || len(senders) != 1 || senders[0] != "orders@office.test" {
		t.Fatalf("sender aliases = %v, err = %v", senders, err)
	}
	must("alias", "send-as", "orders@office.test", "off")
	must("alias", "delete", "orders@office.test")
	must("mailbox", "disable", box.Email)
	if _, err := live.Authenticate(box.Email, password); !errors.Is(err, store.ErrAuth) {
		t.Fatalf("disabled mailbox authentication: %v", err)
	}
	must("mailbox", "enable", box.Email)
	setPasswordInput(t, "new-test-password")
	must("mailbox", "passwd", box.Email)
	if _, err := live.Authenticate(box.Email, "new-test-password"); err != nil {
		t.Fatal(err)
	}
	if err := admin("mailbox", "delete", "admin@localhost"); !errors.Is(err, store.ErrLastAdmin) {
		t.Fatalf("last administrator deletion: %v", err)
	}
	if err := live.Enqueue(box.Email, "user@remote.test", ""); err != nil {
		t.Fatal(err)
	}
	must("queue", "retry", "1")
	must("queue", "delete", "1")
	must("access", "set", "admin@localhost")
	must("mailbox", "delete", box.Email)
	must("domain", "delete", "office.test")
	must("status")
}

func setPasswordInput(t *testing.T, password string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, []byte(password+"\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	input, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	prev := os.Stdin
	os.Stdin = input
	t.Cleanup(func() {
		os.Stdin = prev
		input.Close()
	})
}
