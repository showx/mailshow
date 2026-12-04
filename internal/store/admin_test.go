package store

import (
	"errors"
	"testing"
)

func TestConcurrentMailboxAdministration(t *testing.T) {
	dir := t.TempDir()
	service, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	cli, err := OpenExisting(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	domain, err := service.CreateDomain("example.test")
	if err != nil {
		t.Fatal(err)
	}
	a, err := service.CreateMailbox(domain.ID, "a", "", "password123", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, err := service.CreateMailbox(domain.ID, "b", "", "password123", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	newPassword := "new-password123"
	off := false
	start := make(chan struct{})
	done := make(chan error, 2)
	go func() {
		<-start
		_, err := service.UpdateMailbox(a.ID, MailboxPatch{Password: &newPassword, IsAdmin: &off})
		done <- err
	}()
	go func() {
		<-start
		done <- cli.DeleteMailbox(b.ID)
	}()
	close(start)

	var refused int
	for i := 0; i < 2; i++ {
		err := <-done
		if errors.Is(err, ErrLastAdmin) {
			refused++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if refused != 1 {
		t.Fatalf("last-admin protection rejected %d operations, want 1", refused)
	}

	// A password reset and a profile edit must both survive an overlapping write.
	name := "updated name"
	start = make(chan struct{})
	go func() {
		<-start
		_, err := service.UpdateMailbox(a.ID, MailboxPatch{Password: &newPassword})
		done <- err
	}()
	go func() {
		<-start
		_, err := cli.UpdateMailbox(a.ID, MailboxPatch{DisplayName: &name})
		done <- err
	}()
	close(start)
	for i := 0; i < 2; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	updated, err := service.Authenticate(a.Email, newPassword)
	if err != nil {
		t.Fatal(err)
	}
	if updated.DisplayName != name {
		t.Fatalf("password reset overwrote the display name %q", updated.DisplayName)
	}
}
