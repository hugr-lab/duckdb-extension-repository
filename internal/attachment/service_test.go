package attachment_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob/fs"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store/storetest"
)

var ctx = context.Background()

// rights is an authorizer by actor: the verbs each holds, on the server, tenant-wide in its tenant,
// or on an extension (no channel).
type rights map[string][]string

func (r rights) Allow(_ context.Context, a authz.Actor, verb authz.Verb, res authz.Resource) error {
	if res.Channel != "" {
		return authz.ErrDenied // the test's grants have no channel
	}
	for _, v := range r[a.String()] {
		scope, held, _ := strings.Cut(v, "@") // admin@server, admin@tenant, publish@tresor
		switch {
		case held == "server": // a server administrator holds every verb
			return nil
		case held == "tenant" && scope == "admin" && verb == authz.VerbAudit && res.Tenant == a.Tenant: // admin on the tenant implies audit
			return nil
		case authz.Verb(scope) != verb:
		case res.Tenant == "" || res.Tenant != a.Tenant: // the server's resource, another tenant's
		case held == "tenant", held == res.Package:
			return nil
		}
	}
	return authz.ErrDenied
}

var (
	admin     = authz.Actor{Kind: authz.ActorPrincipal, ID: "acme/kc|tom", Tenant: "acme"}
	extAdmin  = authz.Actor{Kind: authz.ActorPrincipal, ID: "acme/kc|eve", Tenant: "acme"}
	auditor   = authz.Actor{Kind: authz.ActorPrincipal, ID: "acme/kc|ann", Tenant: "acme"}
	publisher = authz.Actor{Kind: authz.ActorPublisher, ID: "acme", Tenant: "acme"} // spec 0053 phase 5a-3: every key of acme
	nobody    = authz.Actor{Kind: authz.ActorPrincipal, ID: "acme/kc|nob", Tenant: "acme"}
	betaAdmin = authz.Actor{Kind: authz.ActorPrincipal, ID: "beta/kc|bea", Tenant: "beta"}
	server    = authz.Actor{Kind: authz.ActorServer, ID: "ops|root"}
	acme      = attachment.Scope{Tenant: "acme"}
	beta      = attachment.Scope{Tenant: "beta"}
)

type env struct {
	st    *store.Store
	svc   *attachment.Service
	blobs *fs.Store
	t     store.Tenant
	body  string // tresor 1.0's body, published by acme's keys
	other string // tresor 1.1's body, an administrator's upload
	up    string // the body of tresor from acme's upstream (spec 0053 phase 5b-2: not acme's own source)
	upSrc string // that upstream's source
	// upName and upID are how routes name it (spec 0053 phase 5b-5): upstream:<name> while it is live,
	// upstream-id:<id> once removed
	upName, upID string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	st := storetest.SQLite(t)
	fsStore, err := fs.Open(filepath.Join(t.TempDir(), "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	bs, err := blob.NewService(ctx, st, []blob.Domain{{Name: "default", Kind: "fs", Store: fsStore}},
		blob.Options{SpoolDir: filepath.Join(t.TempDir(), "spool"), MaxBody: 1 << 20, MaxIngests: 2, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bs.Close() })
	e := &env{st: st, blobs: fsStore, body: strings.Repeat("a", 64), other: strings.Repeat("b", 64), up: strings.Repeat("c", 64)}
	tn, bt := store.Tenant{Name: "acme"}, store.Tenant{Name: "beta"}
	up := store.Upstream{Name: "repo", Kind: store.UpstreamRepo, Prefix: "https://repo.example", Mode: store.ModeMirror, Visibility: store.Public,
		State: store.UpstreamActive, CreatedBy: "os:1:t", FetchMode: store.FetchEager, Platforms: []string{"linux_amd64"},
		Entries: []store.UpstreamEntry{{Name: "*"}}}
	if err := st.InTx(ctx, "", func(tx *store.Tx) error {
		for _, x := range []*store.Tenant{&tn, &bt} {
			if err := tx.CreateTenant(ctx, x); err != nil {
				return err
			}
		}
		if err := tx.InsertUpstream(ctx, &up); err != nil {
			return err
		}
		for i, body := range []string{e.body, e.other, e.up} {
			b := store.Build{Source: store.TenantSource(tn.ID), Name: "tresor", PackageVersion: []string{"1.0", "1.1", "1.2"}[i], Platform: "linux_amd64",
				ABI: store.ABICPP, DuckDBVersion: "v2.0.0", BodyHash: body, Origin: []string{store.OriginPublication, store.OriginAdmin, store.OriginAdmin}[i],
				CreatedBy: []string{publisher.String(), admin.String(), "os:1:t"}[i]}
			if body == e.up {
				b.Source = store.UpstreamSource(up.ID)
			}
			// an upstream's intake names no tenant (spec 0053 phase 5b-6)
			if err := tx.FindOrInsertBuild(ctx, store.SourceTenant(b.Source), &b); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.t, e.upSrc, e.upName, e.upID = tn, store.UpstreamSource(up.ID), "upstream:"+up.Name, "upstream-id:"+up.ID
	e.svc = &attachment.Service{Store: st, Blob: bs, Authz: rights{
		admin.String():     {"admin@tenant"},
		extAdmin.String():  {"admin@tresor"},
		auditor.String():   {"audit@tenant"},
		publisher.String(): {"publish@tresor"},
		betaAdmin.String(): {"admin@tenant"},
		server.String():    {"admin@server"},
	}}
	return e
}

const sbom = `{"bomFormat":"CycloneDX","specVersion":"1.5","components":[{"type":"library"}]}`

func (e *env) in(body, kind, mt, doc string) attachment.AttachInput {
	return attachment.AttachInput{BodyHash: body, Kind: kind, MediaType: mt, Title: "SBOM", Content: []byte(doc)}
}

var tresor = pkgtype.Of("tresor")

// Spec 0011 and spec 0053 phase 5b-2: a tenant writes its own source's documents (its administrators
// any kind but a report, its keys an SBOM or provenance of a body they published), reads what it sees
// and changes only what it wrote; the server writes any source's, any kind.
func TestAttachRules(t *testing.T) {
	e := newEnv(t)
	own := store.TenantSource(e.t.ID)
	// an administrator attaches any kind but a report, as the tenant's own source; an extension
	// administrator too
	a, err := e.svc.Attach(ctx, admin, acme, tresor, e.in(e.body, store.KindSBOM, attachment.CycloneDX, sbom))
	if err != nil || a.Source != own || a.WrittenBy != store.WriterSource || a.Visibility != store.VisibleAdministrators || a.Summary == "" {
		t.Fatalf("admin: %+v %v", a, err)
	}
	if _, err := e.svc.Attach(ctx, extAdmin, acme, tresor, e.in(e.body, store.KindNotes, attachment.Markdown, "# ok")); err != nil {
		t.Fatalf("extension admin: %v", err)
	}
	// a publisher key: an SBOM or provenance, for a body the tenant's keys published, as publisher:acme
	p, err := e.svc.Attach(ctx, publisher, acme, tresor, e.in(e.body, store.KindSBOM, attachment.CycloneDX, sbom))
	if err != nil || p.WrittenBy != store.WriterSource || p.AttachedBy != publisher.String() {
		t.Fatalf("publisher: %+v %v", p, err)
	}
	// it supersedes its own, whichever key wrote it (one actor)
	if p2, err := e.svc.Attach(ctx, publisher, acme, tresor, attachment.AttachInput{BodyHash: e.body, Kind: store.KindSBOM,
		MediaType: attachment.CycloneDX, Title: "x", Content: []byte(sbom), Supersedes: p.ID}); err != nil || p2.Supersedes != p.ID {
		t.Fatalf("a publisher superseding its own: %+v %v", p2, err)
	}
	// the server: any kind, a report included, about any source's body
	report := attachment.AttachInput{BodyHash: e.body, Kind: store.KindReport, MediaType: attachment.Report, Title: "Report",
		Content: reportOf(e.body)}
	r, err := e.svc.Attach(ctx, server, attachment.Scope{Source: "tenant:acme"}, tresor, report)
	if err != nil || r.Source != own || r.WrittenBy != store.WriterServer || r.AttachedBy != server.String() {
		t.Fatalf("the server's report: %+v %v", r, err)
	}
	upReport := report
	upReport.BodyHash, upReport.Content = e.up, reportOf(e.up)
	ur, err := e.svc.Attach(ctx, server, attachment.Scope{Source: e.upName}, tresor, upReport)
	if err != nil || ur.Source != e.upSrc {
		t.Fatalf("the server's report on an upstream's build: %+v %v", ur, err)
	}
	for name, c := range map[string]struct {
		a   authz.Actor
		sc  attachment.Scope
		in  attachment.AttachInput
		err error
	}{
		"a tenant's report":               {admin, acme, report, attachment.ErrReport},
		"a key's report":                  {publisher, acme, report, store.ErrInvalid},
		"a publisher's review":            {publisher, acme, e.in(e.body, store.KindReview, attachment.Review, "{}"), store.ErrInvalid},
		"a publisher, a body not its own": {publisher, acme, e.in(e.other, store.KindSBOM, attachment.CycloneDX, sbom), store.ErrInvalid},
		"a publisher superseding the tenant": {publisher, acme, attachment.AttachInput{BodyHash: e.body, Kind: store.KindSBOM, MediaType: attachment.CycloneDX,
			Title: "x", Content: []byte(sbom), Supersedes: a.ID}, store.ErrInvalid},
		"the tenant superseding the server": {admin, acme, attachment.AttachInput{BodyHash: e.body, Kind: store.KindReport, MediaType: attachment.Report,
			Title: "x", Content: reportOf(e.body), Supersedes: r.ID}, attachment.ErrReport},
		"the tenant's notes superseding the server's": {admin, acme, attachment.AttachInput{BodyHash: e.body, Kind: store.KindNotes, MediaType: attachment.Markdown,
			Title: "x", Content: []byte("x"), Supersedes: r.ID}, store.ErrInvalid},
		"the server superseding the tenant": {server, attachment.Scope{Source: "tenant:acme"}, attachment.AttachInput{BodyHash: e.body, Kind: store.KindSBOM,
			MediaType: attachment.CycloneDX, Title: "x", Content: []byte(sbom), Supersedes: a.ID}, store.ErrInvalid},
		"another source's body":          {admin, acme, e.in(e.up, store.KindNotes, attachment.Markdown, "x"), attachment.ErrNoBody},
		"another source named":           {admin, attachment.Scope{Tenant: "acme", Source: "upstream:repo"}, e.in(e.up, store.KindNotes, attachment.Markdown, "x"), store.ErrInvalid},
		"a tenant on the server's route": {admin, attachment.Scope{Source: "tenant:acme"}, e.in(e.body, store.KindNotes, attachment.Markdown, "x"), authz.ErrDenied},
		"another tenant":                 {betaAdmin, acme, e.in(e.body, store.KindNotes, attachment.Markdown, "x"), authz.ErrDenied},
		"the server, no such source":     {server, attachment.Scope{Source: "tenant:nope"}, e.in(e.body, store.KindNotes, attachment.Markdown, "x"), store.ErrNotFound},
		"an auditor":                     {auditor, acme, e.in(e.body, store.KindNotes, attachment.Markdown, "x"), authz.ErrDenied},
		"nobody":                         {nobody, acme, e.in(e.body, store.KindNotes, attachment.Markdown, "x"), authz.ErrDenied},
		"a body not held":                {admin, acme, e.in(strings.Repeat("d", 64), store.KindNotes, attachment.Markdown, "x"), attachment.ErrNoBody},
		"not what it says":               {admin, acme, e.in(e.body, store.KindSBOM, attachment.CycloneDX, "{}"), store.ErrInvalid},
		"a wrong media type":             {admin, acme, e.in(e.body, store.KindSBOM, "text/html", sbom), store.ErrInvalid},
		"too large":                      {admin, acme, e.in(e.body, store.KindNotes, attachment.Markdown, strings.Repeat("x", attachment.DefaultMaxSize+1)), store.ErrInvalid},
		"a bad body hash":                {admin, acme, e.in("ABC", store.KindNotes, attachment.Markdown, "x"), store.ErrInvalid},
	} {
		if _, err := e.svc.Attach(ctx, c.a, c.sc, tresor, c.in); !errors.Is(err, c.err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := e.svc.Attach(ctx, admin, acme, pkgtype.Of("acl"), e.in(e.body, store.KindNotes, attachment.Markdown, "x")); !errors.Is(err, attachment.ErrNoBody) {
		t.Errorf("another name's body: %v", err) // tresor's body is not acl's
	}

	// reading: administrators and auditors see the tenant's own source's documents, the server's
	// report on its build among them (rule 1), not the server's report on its upstream's build (no
	// row); content checked against its hash
	ids := func(as []store.Attachment) []string {
		var out []string
		for _, x := range as {
			out = append(out, x.ID)
		}
		slices.Sort(out)
		return out
	}
	for _, who := range []authz.Actor{admin, extAdmin, auditor} {
		if all, err := e.svc.List(ctx, who, acme, tresor, ""); err != nil || len(all) != 5 || slices.Contains(ids(all), ur.ID) {
			t.Errorf("%s lists: %d %v", who, len(all), err)
		}
	}
	if all, err := e.svc.List(ctx, admin, attachment.Scope{Tenant: "acme", Source: "upstream:repo"}, tresor, ""); err != nil || len(all) != 0 {
		t.Errorf("narrowed to its upstream: %d %v", len(all), err)
	}
	if all, err := e.svc.List(ctx, server, attachment.Scope{Source: e.upName}, tresor, ""); err != nil || len(all) != 1 || all[0].ID != ur.ID {
		t.Errorf("the server's list of the upstream's entry: %d %v", len(all), err)
	}
	if _, err := e.svc.List(ctx, publisher, acme, tresor, ""); !errors.Is(err, authz.ErrDenied) {
		t.Errorf("a publisher lists: %v", err)
	}
	if _, err := e.svc.Get(ctx, admin, acme, tresor, ur.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a document the tenant does not see: %v", err)
	}
	var b []byte
	if err := e.svc.Content(ctx, auditor, acme, tresor, a.ID, func(_ store.Attachment, c []byte) error { b = c; return nil }); err != nil || string(b) != sbom {
		t.Fatalf("content: %q %v", b, err)
	}
	if err := e.blobs.Put(ctx, blob.AttachmentKey(a.ID), strings.NewReader(strings.Replace(sbom, "1.5", "1.6", 1)), int64(len(sbom))); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Content(ctx, admin, acme, tresor, a.ID, func(store.Attachment, []byte) error { return nil }); !errors.Is(err, blob.ErrCorrupt) {
		t.Fatalf("a changed object: %v", err)
	}

	// visibility is a tenant administrator's of its own source's documents, the server's of the
	// server's, with the version
	readers := store.VisibleReaders
	if _, err := e.svc.SetVisibility(ctx, extAdmin, acme, tresor, a.ID, readers, 0); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("an extension admin's visibility: %v", err)
	}
	if _, err := e.svc.SetVisibility(ctx, admin, acme, tresor, r.ID, readers, 0); !errors.Is(err, attachment.ErrNotWriter) {
		t.Fatalf("the tenant changes the server's report: %v", err)
	}
	if x, err := e.svc.SetVisibility(ctx, server, attachment.Scope{Source: "tenant:acme"}, tresor, r.ID, readers, 1); err != nil || x.Visibility != readers {
		t.Fatalf("the server's report made readers': %+v %v", x, err)
	}
	// the server changes any document (moderation): a key's made readers' and back
	for _, v := range []string{readers, store.VisibleAdministrators} {
		if x, err := e.svc.SetVisibility(ctx, server, attachment.Scope{Source: "tenant:acme"}, tresor, p.ID, v, 0); err != nil || x.Visibility != v {
			t.Fatalf("the server changes the tenant's document: %+v %v", x, err)
		}
	}
	if _, err := e.svc.SetVisibility(ctx, admin, acme, tresor, a.ID, readers, 9); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("a stale version: %v", err)
	}
	x, err := e.svc.SetVisibility(ctx, admin, acme, tresor, a.ID, readers, 1)
	if err != nil || x.Visibility != store.VisibleReaders || x.Version != 2 {
		t.Fatalf("readers: %+v %v", x, err)
	}
	// a change to what it is already: still a stale If-Match is refused
	if _, err := e.svc.SetVisibility(ctx, admin, acme, tresor, a.ID, readers, 1); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("a stale no-op: %v", err)
	}

	// readers see a chain's head only: a newer administrators-only version hides the older one; a
	// body of another source is another body
	all, _ := e.st.Documents(ctx, store.DocumentFilter{PackageType: pkgtype.DuckDBExtension, Name: "tresor", Tenant: e.t.ID})
	view := map[attachment.Body]bool{{Source: own, Hash: e.body}: true}
	if got := attachment.Readable(all, view); len(got) != 2 || !slices.Contains(ids(got), a.ID) || !slices.Contains(ids(got), r.ID) {
		t.Fatalf("readable: %v", ids(got))
	}
	if got := attachment.Readable(all, map[attachment.Body]bool{{Source: e.upSrc, Hash: e.body}: true}); len(got) != 0 {
		t.Fatalf("another source's body: %v", ids(got))
	}
	newer, err := e.svc.Attach(ctx, admin, acme, tresor, attachment.AttachInput{BodyHash: e.body, Kind: store.KindSBOM,
		MediaType: attachment.CycloneDX, Title: "SBOM 2", Content: []byte(sbom), Supersedes: a.ID})
	if err != nil {
		t.Fatal(err)
	}
	all, _ = e.st.Documents(ctx, store.DocumentFilter{PackageType: pkgtype.DuckDBExtension, Name: "tresor", Tenant: e.t.ID})
	if got := attachment.Readable(all, view); len(got) != 1 || got[0].ID != r.ID {
		t.Fatalf("an older version shown in a newer one's place: %v", ids(got))
	}

	// removal: the tenant's administrators of its own source's documents; the server of any; the
	// object goes too
	if err := e.svc.Remove(ctx, auditor, acme, tresor, newer.ID); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("an auditor removes: %v", err)
	}
	if err := e.svc.Remove(ctx, admin, acme, tresor, r.ID); !errors.Is(err, attachment.ErrNotWriter) {
		t.Fatalf("the tenant removes the server's report: %v", err)
	}
	if err := e.svc.Remove(ctx, extAdmin, acme, tresor, newer.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.blobs.Stat(ctx, blob.AttachmentKey(newer.ID)); !errors.Is(err, blob.ErrNotFound) {
		t.Fatalf("the object stayed: %v", err)
	}
	if _, err := e.svc.Get(ctx, admin, acme, tresor, newer.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a removed document: %v", err)
	}
	if err := e.svc.Remove(ctx, server, attachment.Scope{Source: "tenant:acme"}, tresor, p.ID); err != nil {
		t.Fatalf("the server removes a key's document: %v", err)
	}
	// a server administrator on the tenant's route writes as the server (a report too), and the
	// tenant's administrators change none of it
	sr, err := e.svc.Attach(ctx, server, acme, tresor, report)
	if err != nil || sr.WrittenBy != store.WriterServer || sr.Source != own {
		t.Fatalf("the server on the tenant's route: %+v %v", sr, err)
	}
	if err := e.svc.Remove(ctx, admin, acme, tresor, sr.ID); !errors.Is(err, attachment.ErrNotWriter) {
		t.Fatalf("the tenant removes the server's: %v", err)
	}
	if _, err := e.svc.Attach(ctx, server, acme, tresor, attachment.AttachInput{BodyHash: e.body, Kind: store.KindReport,
		MediaType: attachment.Report, Title: "Report 2", Content: reportOf(e.body), Supersedes: r.ID}); err != nil {
		t.Fatalf("the server supersedes its report from the tenant's route: %v", err)
	}
	// events: the tenant's own acts in the tenant only; the server's at the server and in the source's
	// tenant (an upstream's: at the server only)
	tev, _ := e.st.ListEvents(ctx, e.t.ID, store.EventFilter{Kind: "attachment.add", Limit: 20})
	sev, _ := e.st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "attachment.add", Limit: 20})
	if len(tev) != 8 || len(sev) != 4 || !strings.HasPrefix(tev[0].Subject, "ext:tresor/attachment:") {
		t.Fatalf("events: %d in the tenant, %d at the server: %+v", len(tev), len(sev), tev)
	}
	for _, ev := range sev {
		if ev.Actor != server.String() {
			t.Errorf("a tenant's own act at the server: %+v", ev)
		}
	}
}

// reportOf is a report about one body (spec 0045's kind).
func reportOf(body string) []byte {
	return []byte(`{"envelope":"kista.report.v1","report":"rep-1","issue":1,"issued_at":"2026-12-09T10:00:00Z","depth":"static",` +
		`"subject":{"bodies":[{"hash":"` + body + `","read":true}]},"html":"<h1>R</h1>"}`)
}

// Spec 0053 phase 5b-2 with two tenants: a tenant sees another source's documents only when a server
// administrator made the entry's visible to it, as long as the row stays: the server's documents and
// the source's readers heads, never one the source keeps to its administrators; documents.set is told
// in the tenant, at the server and in the source's tenant. The rows are a server administrator's to
// write, the tenant's auditors' to read, their sources named as the tenant names them (a live
// upstream, the server's, by name).
func TestDocumentVisibility(t *testing.T) {
	e := newEnv(t)
	r, err := e.svc.Attach(ctx, server, attachment.Scope{Source: "tenant:acme"}, tresor, attachment.AttachInput{BodyHash: e.body,
		Kind: store.KindReport, MediaType: attachment.Report, Title: "Report", Content: reportOf(e.body)})
	if err != nil {
		t.Fatal(err)
	}
	notes, err := e.svc.Attach(ctx, admin, acme, tresor, e.in(e.body, store.KindNotes, attachment.Markdown, "# ours"))
	if err != nil {
		t.Fatal(err)
	}
	sees := func() []store.Attachment {
		t.Helper()
		all, err := e.svc.List(ctx, betaAdmin, beta, tresor, "")
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	if got := sees(); len(got) != 0 {
		t.Fatalf("beta without a row: %v", got)
	}
	for name, a := range map[string]authz.Actor{"the tenant's administrator": betaAdmin, "another tenant's": admin} {
		if _, _, err := e.svc.SetTenantDocuments(ctx, a, "beta", "tenant:acme", tresor); !errors.Is(err, authz.ErrDenied) {
			t.Errorf("%s sets a row: %v", name, err)
		}
	}
	v, created, err := e.svc.SetTenantDocuments(ctx, server, "beta", "tenant:acme", tresor)
	if err != nil || !created || v.Label != "tenant:acme" || v.SetBy != server.String() {
		t.Fatalf("a row: %+v %v %v", v, created, err)
	}
	if _, created, err := e.svc.SetTenantDocuments(ctx, server, "beta", "tenant:acme", tresor); err != nil || created {
		t.Fatalf("again: %v %v", created, err)
	}
	if got := sees(); len(got) != 1 || got[0].ID != r.ID {
		t.Fatalf("beta with a row, acme's notes kept to its administrators: %v", got)
	}
	if _, err := e.svc.SetVisibility(ctx, admin, acme, tresor, notes.ID, store.VisibleReaders, 0); err != nil {
		t.Fatal(err)
	}
	if got := sees(); len(got) != 2 {
		t.Fatalf("beta with a row, acme's notes shown to readers: %v", got)
	}
	if labels, err := e.svc.Labels(ctx, sees()); err != nil || store.Label(labels, r.Source) != "tenant:acme" {
		t.Fatalf("its source as beta names it: %v %v", labels, err)
	}
	// beta reads, never changes it
	for _, id := range []string{r.ID, notes.ID} {
		if err := e.svc.Remove(ctx, betaAdmin, beta, tresor, id); !errors.Is(err, attachment.ErrNotWriter) {
			t.Fatalf("beta removes it: %v", err)
		}
	}
	rows, err := e.svc.TenantDocuments(ctx, server, "beta", store.TenantDocumentsAfter{}, 0)
	if err != nil || len(rows) != 1 || rows[0].Label != "tenant:acme" || rows[0].Name != "tresor" {
		t.Fatalf("beta's rows: %+v %v", rows, err)
	}
	if _, err := e.svc.TenantDocuments(ctx, admin, "beta", store.TenantDocumentsAfter{}, 0); !errors.Is(err, authz.ErrDenied) {
		t.Fatalf("another tenant reads beta's rows: %v", err)
	}
	// one entry's row (spec 0053 phase 5c-9, P43): read as the list is, by a server administrator and the
	// tenant's administrators and auditors, the source by its label; no row, ErrNotFound
	for name, a := range map[string]authz.Actor{"a server administrator": server, "beta's administrator": betaAdmin} {
		if v, err := e.svc.TenantDocumentsOf(ctx, a, "beta", "tenant:acme", tresor); err != nil || v.Label != "tenant:acme" || v.Name != "tresor" ||
			v.SetBy != server.String() {
			t.Errorf("%s reads beta's row: %+v %v", name, v, err)
		}
	}
	for name, a := range map[string]authz.Actor{"another tenant's administrator": admin, "another tenant's auditor": auditor, "nobody": nobody} {
		if _, err := e.svc.TenantDocumentsOf(ctx, a, "beta", "tenant:acme", tresor); !errors.Is(err, authz.ErrDenied) {
			t.Errorf("%s reads beta's row: %v", name, err)
		}
	}
	if _, err := e.svc.TenantDocumentsOf(ctx, admin, "acme", "tenant:acme", tresor); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("acme's row of its own source, none: %v", err)
	}
	if _, err := e.svc.TenantDocumentsOf(ctx, server, "beta", "upstream:nope", tresor); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("no such source: %v", err)
	}
	// labels: acme's upstream seen by beta through a row is named as acme names it (spec 0053 phase
	// 5b-5: upstream names are unique server-wide)
	ur, err := e.svc.Attach(ctx, server, attachment.Scope{Source: e.upName}, tresor, attachment.AttachInput{BodyHash: e.up,
		Kind: store.KindReport, MediaType: attachment.Report, Title: "Upstream report", Content: reportOf(e.up)})
	if err != nil {
		t.Fatal(err)
	}
	for _, tn := range []string{"beta", "acme"} {
		if _, _, err := e.svc.SetTenantDocuments(ctx, server, tn, e.upName, tresor); err != nil {
			t.Fatal(err)
		}
	}
	if labels, err := e.svc.Labels(ctx, []store.Attachment{ur}); err != nil || store.Label(labels, ur.Source) != "upstream:repo" {
		t.Errorf("the upstream's label: %v %v", labels, err)
	}
	// the rows: a server administrator and the tenant's own read them by the upstream's name while it
	// is live (spec 0053 phase 5b-5), by its id once removed (phase 5c-1: one form)
	namedRows := func(a authz.Actor, tn, want string) {
		t.Helper()
		rows, err := e.svc.TenantDocuments(ctx, a, tn, store.TenantDocumentsAfter{}, 0)
		if err != nil || !slices.ContainsFunc(rows, func(v attachment.Visibility) bool { return v.Label == want }) {
			t.Errorf("%s's rows for %s name the upstream %s: %+v %v", tn, a, want, rows, err)
		}
	}
	namedRows(server, "acme", "upstream:repo")
	namedRows(server, "beta", "upstream:repo")
	namedRows(admin, "acme", "upstream:repo")
	namedRows(betaAdmin, "beta", "upstream:repo")
	if v, _, err := e.svc.SetTenantDocuments(ctx, server, "acme", e.upName, tresor); err != nil || v.Label != "upstream:repo" {
		t.Errorf("the PUT's answer names the upstream as the server does: %+v %v", v, err)
	}
	// acme's auditor reads its row, named by the upstream's id too (spec 0053 phase 5c-9)
	for _, src := range []string{e.upName, e.upID} {
		if v, err := e.svc.TenantDocumentsOf(ctx, auditor, "acme", src, tresor); err != nil || v.Label != "upstream:repo" {
			t.Errorf("acme's auditor reads its row by %s: %+v %v", src, v, err)
		}
	}
	// named by its id, a live upstream is answered by its name (spec 0053 phase 5b-5)
	if v, _, err := e.svc.SetTenantDocuments(ctx, server, "acme", e.upID, tresor); err != nil || v.Label != "upstream:repo" {
		t.Errorf("the PUT by the upstream's id: %+v %v", v, err)
	}
	// documents.set: in beta, at the server and in acme (the source's tenant), these two naming beta;
	// acme's own row of its upstream is told in acme without naming a tenant
	acmeEvs, _ := e.st.ListEvents(ctx, e.t.ID, store.EventFilter{Kind: "documents.set", Limit: 10})
	srvEvs, _ := e.st.ListEvents(ctx, audit.ServerTenant, store.EventFilter{Kind: "documents.set", Limit: 10})
	named := func(evs []store.Event, data string) bool {
		return slices.ContainsFunc(evs, func(ev store.Event) bool { return strings.Contains(ev.Data, data) })
	}
	if len(acmeEvs) != 2 || !named(acmeEvs, `"source":"tenant:acme","tenant":"beta"`) || !named(acmeEvs, `"source":"upstream:repo"}`) ||
		len(srvEvs) != 3 || !named(srvEvs, `"tenant":"acme"`) {
		t.Fatalf("documents.set in acme and at the server: %+v %+v", acmeEvs, srvEvs)
	}
	if _, _, err := e.svc.SetTenantDocuments(ctx, server, "beta", "upstream:nope", tresor); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("no such source: %v", err)
	}
	evs, _ := e.st.ListEvents(ctx, rows[0].TenantID, store.EventFilter{Kind: "documents.set", Limit: 10})
	if len(evs) != 2 || evs[1].Subject != "ext:tresor" || !strings.Contains(evs[1].Data, `"source":"tenant:acme"`) ||
		strings.Contains(evs[1].Data, `"tenant"`) {
		t.Fatalf("documents.set in beta: %+v", evs)
	}
	if err := e.svc.ClearTenantDocuments(ctx, server, "beta", "tenant:acme", tresor); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.ClearTenantDocuments(ctx, server, "beta", "tenant:acme", tresor); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cleared twice: %v", err)
	}
	if got := sees(); len(got) != 1 || got[0].ID != ur.ID { // the upstream's row stays
		t.Fatalf("beta after the row: %v", got)
	}
	// a removed upstream's row clears by its id, as the server names it
	if err := e.st.InTx(ctx, "", func(tx *store.Tx) error {
		u, err := tx.GetUpstream(ctx, "repo")
		if err != nil {
			return err
		}
		return tx.DeleteUpstream(ctx, u, 0)
	}); err != nil {
		t.Fatal(err)
	}
	namedRows(server, "acme", e.upID)
	namedRows(admin, "acme", e.upID)
	if labels, err := e.svc.Labels(ctx, []store.Attachment{ur}); err != nil || store.Label(labels, ur.Source) != e.upID || !labels[ur.Source].Removed {
		t.Errorf("a removed upstream's documents: %v %v, want %s", labels, err, e.upID)
	}
	if err := e.svc.ClearTenantDocuments(ctx, server, "acme", e.upID, tresor); err != nil {
		t.Fatalf("a removed upstream's row cleared by its id: %v", err)
	}
	// a row of another type is its own (spec 0034): read with its type, never the default's
	typed := pkgtype.Key{Type: "test_package", Name: "tresor"}
	if _, err := e.svc.TenantDocumentsOf(ctx, betaAdmin, "beta", "tenant:acme", typed); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a typed row before it is written: %v", err)
	}
	if _, _, err := e.svc.SetTenantDocuments(ctx, server, "beta", "tenant:acme", typed); err != nil {
		t.Fatal(err)
	}
	if v, err := e.svc.TenantDocumentsOf(ctx, betaAdmin, "beta", "tenant:acme", typed); err != nil || v.PackageType != "test_package" || v.Name != "tresor" {
		t.Errorf("the typed row: %+v %v", v, err)
	}
	if _, err := e.svc.TenantDocumentsOf(ctx, betaAdmin, "beta", "tenant:acme", tresor); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the default type's row, cleared above: %v", err)
	}
	if err := e.svc.ClearTenantDocuments(ctx, server, "beta", "tenant:acme", typed); err != nil {
		t.Fatal(err)
	}
}

// Spec 0053 phase 5b-2 (post-PR review): a server administrator's change on a tenant's route about
// another source's document is the server's act about that source: told at the server and in that
// source's tenant, never in the route's tenant, the source named as the server names it.
func TestServerModerationStreams(t *testing.T) {
	e := newEnv(t)
	bt, err := e.st.GetTenant(ctx, "beta")
	if err != nil {
		t.Fatal(err)
	}
	kinds := []string{"attachment.change", "attachment.remove"}
	told := func(tenantID string) []store.Event {
		t.Helper()
		evs, err := e.st.ListEvents(ctx, tenantID, store.EventFilter{Kinds: kinds, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		return evs
	}
	// an upstream's document, moderated on acme's route (acme sees it by a row): the server only
	ur, err := e.svc.Attach(ctx, server, attachment.Scope{Source: e.upName}, tresor, attachment.AttachInput{BodyHash: e.up,
		Kind: store.KindReport, MediaType: attachment.Report, Title: "Upstream report", Content: reportOf(e.up)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.SetTenantDocuments(ctx, server, "acme", e.upName, tresor); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetVisibility(ctx, server, acme, tresor, ur.ID, store.VisibleReaders, 0); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Remove(ctx, server, acme, tresor, ur.ID); err != nil {
		t.Fatal(err)
	}
	if evs := told(e.t.ID); len(evs) != 0 {
		t.Fatalf("an upstream's document's moderation told in acme: %+v", evs)
	}
	srv := told(audit.ServerTenant)
	if len(srv) != 2 || !strings.Contains(srv[0].Data, `"source":"upstream:repo"`) || !strings.Contains(srv[1].Data, `"source":"upstream:repo"`) {
		t.Fatalf("at the server: %+v", srv)
	}
	// acme's own notes, moderated on beta's route (beta sees them by a row): the server and acme, the
	// source tenant:acme, beta told nothing
	notes, err := e.svc.Attach(ctx, admin, acme, tresor, e.in(e.body, store.KindNotes, attachment.Markdown, "# ours"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetVisibility(ctx, admin, acme, tresor, notes.ID, store.VisibleReaders, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.SetTenantDocuments(ctx, server, "beta", "tenant:acme", tresor); err != nil {
		t.Fatal(err)
	}
	before := len(told(e.t.ID))
	if err := e.svc.Remove(ctx, server, beta, tresor, notes.ID); err != nil {
		t.Fatal(err)
	}
	if evs := told(bt.ID); len(evs) != 0 {
		t.Fatalf("told in beta, the route's tenant: %+v", evs)
	}
	acmeEvs := told(e.t.ID)
	if len(acmeEvs) != before+1 || acmeEvs[0].Kind != "attachment.remove" || !strings.Contains(acmeEvs[0].Data, `"source":"tenant:acme"`) ||
		acmeEvs[0].Actor != server.String() {
		t.Fatalf("told in acme: %+v", acmeEvs)
	}
	if srv := told(audit.ServerTenant); len(srv) != 3 || srv[0].Kind != "attachment.remove" || !strings.Contains(srv[0].Data, `"source":"tenant:acme"`) {
		t.Fatalf("at the server: %+v", srv)
	}
}
