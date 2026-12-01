package store

import (
	"errors"
	"slices"
	"testing"
)

func delegationMailbox(t *testing.T, s *Store, domainID int64, local string) *Mailbox {
	t.Helper()
	m, err := s.CreateMailbox(domainID, local, "", "password123", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDelegatedMailboxGrants(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d, err := s.CreateDomain("example.test")
	if err != nil {
		t.Fatal(err)
	}
	actor := delegationMailbox(t, s, d.ID, "actor")
	b := delegationMailbox(t, s, d.ID, "b")
	c := delegationMailbox(t, s, d.ID, "c")
	check := func(who, target int64, expected bool) {
		t.Helper()
		got, err := s.CanAccessMailbox(who, target)
		if err != nil || got != expected {
			t.Fatalf("access %d -> %d = %v, err %v", who, target, got, err)
		}
	}
	check(actor.ID, actor.ID, true)
	check(actor.ID, b.ID, false)
	if err := s.ReplaceDelegatedMailboxes(actor.ID, []int64{b.ID, c.ID, b.ID}); err != nil {
		t.Fatal(err)
	}
	check(actor.ID, b.ID, true)
	check(b.ID, actor.ID, false)
	if err := s.ReplaceDelegatedMailboxes(actor.ID, []int64{c.ID, -1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing target: %v", err)
	}
	if err := s.ReplaceDelegatedMailboxes(actor.ID, []int64{actor.ID}); err == nil {
		t.Fatal("self grant accepted")
	}
	off := false
	if _, err := s.UpdateMailbox(c.ID, MailboxPatch{Active: &off}); err != nil {
		t.Fatal(err)
	}
	check(actor.ID, c.ID, false)
	targets, err := s.ListDelegatedMailboxes(actor.ID)
	if err != nil || len(targets) != 1 || targets[0].ID != b.ID || targets[0].PasswordHash != "" {
		t.Fatalf("visible targets: %+v, %v", targets, err)
	}
	ids, err := s.ListDelegatedMailboxIDs(actor.ID)
	if err != nil || !slices.Equal(ids, []int64{b.ID, c.ID}) {
		t.Fatalf("grants lost after invalid replacement or disable: %v, %v", ids, err)
	}
	if err := s.SetDomainActive(d.ID, false); err != nil {
		t.Fatal(err)
	}
	check(actor.ID, b.ID, false)
	// Existing mailbox access permits an authenticated owner to read their own mail.
	check(actor.ID, actor.ID, true)
	if err := s.DeleteMailbox(b.ID); err != nil {
		t.Fatal(err)
	}
	ids, err = s.ListDelegatedMailboxIDs(actor.ID)
	if err != nil || !slices.Equal(ids, []int64{c.ID}) {
		t.Fatalf("deleted target: %v, %v", ids, err)
	}
	if err := s.ReplaceDelegatedMailboxes(actor.ID, nil); err != nil {
		t.Fatal(err)
	}
	ids, err = s.ListDelegatedMailboxIDs(actor.ID)
	if err != nil || ids == nil || len(ids) != 0 {
		t.Fatalf("revoked grants: %v, %v", ids, err)
	}
	if _, err := s.ListDelegatedMailboxIDs(-1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing actor: %v", err)
	}
}

func TestSenderAliasesRequireExplicitSingleTarget(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if s != nil {
			s.Close()
		}
	})
	d, err := s.CreateDomain("example.test")
	if err != nil {
		t.Fatal(err)
	}
	target := delegationMailbox(t, s, d.ID, "target")
	legacy, err := s.CreateAlias(d.ID, "legacy", []string{target.Email})
	if err != nil {
		t.Fatal(err)
	}
	// Use the previous schema, including an existing forwarding alias.
	if _, err := s.db.Exec(`DROP TABLE alias_senders; DROP TABLE mailbox_delegations;
		ALTER TABLE messages DROP COLUMN thread_refs; UPDATE schema_version SET version=4`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want ...string) {
		t.Helper()
		got, err := s.SenderAliases(target.ID)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("sender aliases = %v, expected %v, err %v", got, want, err)
		}
	}
	check()
	a, err := s.GetAlias(legacy.ID)
	if err != nil || a.SendAs || !slices.Equal(a.Destinations, []string{target.Email}) {
		t.Fatalf("old alias: %+v, %v", a, err)
	}
	for _, tc := range []struct {
		source string
		dests  []string
	}{
		{"*", []string{target.Email}},
		{"group", []string{target.Email, "other@example.test"}},
		{"linked", []string{"legacy@example.test"}},
		{"remote", []string{"user@external.test"}},
		{"target", []string{target.Email}},
	} {
		if _, err := s.CreateAliasWithSendAs(d.ID, tc.source, tc.dests, true); err == nil {
			t.Fatalf("ineligible alias %s granted send-as", tc.source)
		}
		if _, err := s.FindAlias(d.ID, tc.source); !errors.Is(err, ErrNotFound) {
			t.Fatalf("partial alias creation for %s: %v", tc.source, err)
		}
	}
	sourceDomain, err := s.CreateDomain("brand.test")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateAliasWithSendAs(sourceDomain.ID, "news", []string{target.Email}, true)
	if err != nil || !second.SendAs {
		t.Fatalf("create enabled alias: %+v, %v", second, err)
	}
	if err := s.SetAliasSendAs(legacy.ID, true); err != nil {
		t.Fatal(err)
	}
	check("news@brand.test", "legacy@example.test")
	if err := s.SetDomainActive(sourceDomain.ID, false); err != nil {
		t.Fatal(err)
	}
	check("legacy@example.test")
	if err := s.SetAliasSendAs(legacy.ID, false); err != nil {
		t.Fatal(err)
	}
	check()
	if err := s.SetDomainActive(sourceDomain.ID, true); err != nil {
		t.Fatal(err)
	}
	delegationMailbox(t, s, sourceDomain.ID, "news")
	check()
	if err := s.SetAliasSendAs(legacy.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteMailbox(target.ID); err != nil {
		t.Fatal(err)
	}
	target = delegationMailbox(t, s, d.ID, "target")
	check()
}
