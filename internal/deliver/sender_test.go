package deliver

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"testing"

	"github.com/emersion/go-msgauth/dkim"

	"mailshow/internal/config"
	"mailshow/internal/store"
)

func TestAliasSubmissionSignsForAliasAndAccountsToMailbox(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, _, err := st.BootstrapAdmin("team@company.test", "demo-password", "Team"); err != nil {
		t.Fatal(err)
	}
	box, err := st.GetMailboxByEmail("team@company.test")
	if err != nil {
		t.Fatal(err)
	}
	brand, err := st.CreateDomain("brand.test")
	if err != nil {
		t.Fatal(err)
	}
	alias, err := st.CreateAliasWithSendAs(brand.ID, "orders", []string{box.Email}, true)
	if err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	svc := New(&config.Config{MaxMessageBytes: 1 << 20}, st, map[string]*rsa.PrivateKey{brand.Name: key})
	const from = "orders@brand.test"
	if err := svc.CheckMailFrom(box, from); err != nil {
		t.Fatal(err)
	}
	input := Input{
		Submission: true, User: box, MailFrom: from, Recipients: []string{"buyer@remote.test"},
		Raw: []byte("From: Orders <orders@brand.test>\r\nTo: buyer@remote.test\r\nSubject: order\r\n\r\nThank you.\r\n"),
	}
	if err := svc.Accept(input); err != nil {
		t.Fatal(err)
	}
	items, err := st.ListQueue(10)
	if err != nil || len(items) != 1 || items[0].MailFrom != box.Email {
		t.Fatalf("unexpected return path: %+v, %v", items, err)
	}
	raw, err := st.ReadRaw(items[0].RawPath)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	verification, err := dkim.VerifyWithOptions(bytes.NewReader(raw), &dkim.VerifyOptions{
		LookupTXT: func(name string) ([]string, error) {
			if name != "mail._domainkey.brand.test" {
				t.Errorf("wrong signing key: %s", name)
			}
			return []string{"v=DKIM1; k=rsa; p=" + base64.StdEncoding.EncodeToString(pub)}, nil
		},
	})
	if err != nil || len(verification) != 1 || verification[0].Err != nil || verification[0].Domain != brand.Name {
		t.Fatalf("alias signature did not verify: %+v, %v", verification, err)
	}
	if err := st.SetAliasSendAs(alias.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := svc.CheckMailFrom(box, from); err == nil {
		t.Fatal("revoked alias remained available for submission")
	}
}
