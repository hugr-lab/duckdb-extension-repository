package e2e

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license/vectors"
	"github.com/hugr-lab/duckdb-extension-repository/internal/licenses"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0053 phase 5b-5: every tenant reads every source. beta's channel follows acme's own source:
// the placement pass places what acme's key publishes (kista_demo, the SDK's extension) into beta's
// prod, signed with beta's key, and the pinned DuckDB installs and loads it from there with a token
// of beta's; the licence beta imported into acme's entry is the one served to it (the key block acme's
// source recorded verifies it in beta).
func TestFollowAnotherTenant(t *testing.T) {
	b := needBuild(t)
	if ext, ok := b.extensions["kista_demo"]; !ok || ext == "" {
		t.Fatal("kista_demo is not built (make e2e-duckdb)")
	}
	signKey, err := vectors.LoadKey("../internal/license/testdata", vectors.TrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	idpKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	idp := &e2eIDP{key: idpKey}
	k := startKistaLicensed(t, b, &auth.Verifier{Fetch: idp}, true)
	ctx := context.Background()
	k.release("httpfs", release.AddOptions{}) // acme's, public: what the session loads first

	// beta: a signed channel with its own key; alice installs from it
	if _, err := k.ten.CreateTenant(ctx, serveAdmin, "beta", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := k.ten.CreateChannel(ctx, serveAdmin, "beta", "prod", store.ChannelSigned, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := k.ten.SetChannelVersions(ctx, serveAdmin, "beta", "prod", []string{b.versionDir}, nil); err != nil {
		t.Fatal(err)
	}
	if err := signer.GenerateKeyFile(filepath.Join(k.keyDir, "beta.pem")); err != nil {
		t.Fatal(err)
	}
	betaKey, err := k.keys.Add(ctx, serveAdmin, "beta", "prod", "file:beta.pem", true)
	if err != nil {
		t.Fatal(err)
	}
	adm := &tenants.AuthAdmin{Store: k.st, Authz: authz.ServerAdmin{}, Fetch: idp, PublicURL: "https://" + k.addr}
	if _, err := adm.AddIssuer(ctx, serveAdmin, "beta", store.Issuer{Name: "corp", URL: e2eIssuer}); err != nil {
		t.Fatal(err)
	}
	if err := adm.AddAudience(ctx, serveAdmin, "beta", "api://kista-beta"); err != nil {
		t.Fatal(err)
	}
	if _, err := adm.AddGrant(ctx, serveAdmin, "beta", "subject:corp|alice", []string{"install"}, tenants.GrantOn{Channel: "prod"}); err != nil {
		t.Fatal(err)
	}

	// acme's key publishes kista_demo; beta's prod follows acme's own source, and the pass (under the
	// API's authorizer, as kista serve's) places it there
	if st := k.publish(t, "kista_demo", k.publisherKey(t, "ci")); st != 201 {
		t.Fatalf("the publication: %d", st)
	}
	if _, err := k.rel.SetFollow(ctx, serveAdmin, "beta", "prod", ownLabel, ""); err != nil {
		t.Fatal(err)
	}
	pass := *k.rel
	pass.Authz = authz.Grants{Store: k.st, Auths: &auth.TenantAuths{Store: k.st}}
	(&release.Placer{Service: &pass, Holder: "e2e", Log: slog.New(slog.DiscardHandler)}).Once(ctx, false)
	acme, err := k.st.GetTenant(ctx, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if rs, err := k.rel.List(ctx, serveAdmin, "beta", "prod", "kista_demo"); err != nil || len(rs) != 1 || rs[0].Source != store.TenantSource(acme.ID) {
		t.Fatalf("placed in beta's prod: %+v %v", rs, err)
	}

	// beta's licence, in acme's entry
	now := time.Now().Unix()
	lic := vectors.Sign(signKey, vectors.Header(signKey), fmt.Sprintf(`{"v":1,"iss":"https://issuer.example","jti":"lic-beta","sub":"beta",`+
		`"holder":"Beta Test","ext":"kista_demo","plan":"team","limits":{"max_attached_sources":5},"iat":%d,"exp":%d}`, now-60, now+30*86400))
	if _, err := k.licenses.Import(ctx, serveAdmin, "beta", "", ownLabel, lic, licenses.Create); err != nil {
		t.Fatalf("beta's licence in acme's entry: %v", err)
	}

	betaURL := "https://" + k.addr + "/beta/prod"
	token := idp.token(t, "alice", "api://kista-beta")
	res := newSession(t, b, map[string]string{"extension_directory": t.TempDir()}).exec(
		createRepo("boot", k.httpURL(), k.pem(t, k.activeKey(t))),
		"INSTALL httpfs FROM boot",
		"LOAD httpfs FROM boot",
		"SET ca_cert_file = "+sqlString(testCA(t).caFile),
		createRepo("r", betaURL, k.pem(t, betaKey)),
		"CREATE SECRET s (TYPE http, BEARER_TOKEN "+sqlString(token)+", SCOPE "+sqlString(betaURL+"/")+")",
		"INSTALL kista_demo FROM r",
		"LOAD kista_demo FROM r",
		"SELECT status, plan, holder, license_id FROM kista_demo_license()",
	)
	mustOK(t, res)
	if got := res[len(res)-1].Rows; len(got) != 1 || got[0][0] != "valid" || got[0][1] != "team" || got[0][2] != "Beta Test" || got[0][3] != "lic-beta" {
		t.Fatalf("the licence served from beta's prod: %v", got)
	}
}
