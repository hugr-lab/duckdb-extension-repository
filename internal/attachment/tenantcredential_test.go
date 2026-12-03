package attachment_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0049: the feed client is not offered tenant credentials. Its Credentials stays the
// configured registry, so a feed given tenant:<name> is refused at add and at a change, and a feed
// whose record names one (written past the service) fails its pass as a credential that is not
// configured, before any token or request; and that holds although the tenant has a credential of
// the name that covers the feed's URL.
func TestFeedTakesNoTenantCredential(t *testing.T) {
	s := newSubscriber(t)
	// the field's type is the configured registry: no resolver of tenant credentials fits it
	func(credential.Registry) {}(s.feeds.Credentials)
	tn, err := s.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	// the tenant's own credential "src", covering the feed's URL
	key := store.ClientKey{TenantID: tn.ID, Fingerprint: "sha256:" + strings.Repeat("c", 64), SignerRef: "file:c", PublicKey: []byte{1}}
	row := store.TenantCredential{TenantID: tn.ID, Name: "src", TokenURL: "https://idp.example/token", ClientID: "c", Prefix: "https://src.example"}
	if err := s.st.InTx(ctx, "", func(tx *store.Tx) error {
		if err := tx.InsertClientKey(ctx, &key, "os:1:t"); err != nil {
			return err
		}
		row.KeyID = key.ID
		return tx.InsertTenantCredential(ctx, &row, "os:1:t")
	}); err != nil {
		t.Fatal(err)
	}
	sp := attachment.FeedSpec{Name: "tenant-cred", URL: srcURL, Credential: "tenant:src", Keys: []string{s.src.fp}, Readers: true,
		Offer: store.OfferChannels, Channels: []string{"prod"}}
	if _, err := s.feeds.Add(ctx, admin, "acme", sp); !errors.Is(err, store.ErrInvalid) || !errors.Is(err, credential.ErrUnknown) {
		t.Fatalf("a feed added with a tenant credential: %v", err)
	}
	// a feed with the configured credential of the same name is added; a change to the tenant's is refused
	f := s.add("feed", nil)
	if f.Credential != "src" {
		t.Fatalf("the feed's credential: %q", f.Credential)
	}
	tenantCred := "tenant:src"
	if _, err := s.feeds.Change(ctx, admin, "acme", "feed", attachment.FeedChange{Credential: &tenantCred}, 0); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("a feed changed to a tenant credential: %v", err)
	}
	// at a pass: a record that names one is not configured, and the source is asked nothing
	if err := store.ExecRaw(ctx, s.st, "UPDATE feeds SET credential = 'tenant:src' WHERE name = 'feed'"); err != nil {
		t.Fatal(err)
	}
	asked := false
	s.src.onKeys = func() { asked = true }
	res := s.run("feed")
	if res.Error != "credential: not configured: tenant:src" || asked {
		t.Fatalf("a pass of a feed naming a tenant credential: %+v, the source asked: %v", res, asked)
	}
}
