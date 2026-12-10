package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// upstreamBuild lands a build of an upstream's name in the catalogue, as its intake would, straight in
// the store (a run needs a server and a remote).
func upstreamBuild(t *testing.T, db, upstreamID, name, bodyHash string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.InTx(ctx, "", func(tx *store.Tx) error {
		b := store.Build{Source: store.UpstreamSource(upstreamID), Name: name, PackageVersion: "1.0", Platform: "linux_amd64",
			ABI: store.ABICPP, DuckDBVersion: "v2.0.0", BodyHash: bodyHash, Origin: store.OriginUpstream, Checked: true, CreatedBy: "os:1:t"}
		return tx.FindOrInsertBuild(ctx, "", &b)
	}); err != nil {
		t.Fatal(err)
	}
}

// serverDocs is a store with two tenants, acme with a build of geo, and an upstream, core, with a build
// of json; the CLI's run on it answers what it wrote on standard output, runErr on standard error.
type serverDocs struct {
	db, sbom, coreID string
	run, runErr      func(want int, args ...string) string
}

func newServerDocs(t *testing.T) serverDocs {
	t.Helper()
	dir := t.TempDir()
	d := serverDocs{db: filepath.Join(dir, "k.db"), sbom: filepath.Join(dir, "sbom.json")}
	cfg := filepath.Join(dir, "kista.yaml")
	if err := os.WriteFile(cfg, []byte("profile: dev\nstore: { kind: sqlite, sqlite: { path: "+d.db+" } }\n"+
		"serve: { multi_tenant: true }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.sbom, []byte(`{"bomFormat":"CycloneDX","specVersion":"1.6","components":[{"type":"library"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	exec := func(t *testing.T, want int, args []string) (string, string) {
		t.Helper()
		var out, errw bytes.Buffer
		if code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s%s", args, code, want, out.String(), errw.String())
		}
		return out.String(), errw.String()
	}
	d.run = func(want int, args ...string) string { t.Helper(); o, _ := exec(t, want, args); return o }
	d.runErr = func(want int, args ...string) string { t.Helper(); _, e := exec(t, want, args); return e }
	d.run(0, "migrate")
	d.run(0, "tenant", "create", "acme")
	d.run(0, "tenant", "create", "beta")
	withdrawable(t, d.db, "acme", "geo", "1.0") // its body: 64 d
	d.run(0, "upstream", "add", "core", "-kind", "duckdb-core", "-platforms", "linux_amd64", "-extensions", "json")
	for _, l := range strings.Split(d.run(0, "upstream", "show", "core"), "\n") {
		if id, ok := strings.CutPrefix(l, "id: "); ok {
			d.coreID = id
		}
	}
	upstreamBuild(t, d.db, d.coreID, "json", strings.Repeat("e", 64))
	return d
}

// add attaches the SBOM to a body of a source's build, answering its id.
func (d serverDocs) add(want int, source, name, bodyHash string) string {
	return strings.TrimSpace(d.run(want, "attachment", "add", source, name, d.sbom, "-body-hash", bodyHash, "-kind", "sbom",
		"-media-type", "application/vnd.cyclonedx+json", "-title", "SBOM"))
}

// Spec 0053 phase 5c-4: the attachment commands act on the server's scope, a source named by its
// form: a tenant's own (tenant:<name>), an upstream's (upstream:<name>) and a removed upstream's
// (upstream-id:<id>), each document the server's and about that source's builds only.
func TestAdminAttachmentSources(t *testing.T) {
	d := newServerDocs(t)
	run, runErr := d.run, d.runErr
	geo, json := strings.Repeat("d", 64), strings.Repeat("e", 64)
	acmeDoc := d.add(0, "tenant:acme", "geo", geo)
	coreDoc := d.add(0, "upstream:core", "json", json)
	d.add(1, "upstream:core", "json", geo) // not a body of the source's build of the name
	d.add(1, "tenant:acme", "json", json)  // the source holds no json
	d.add(1, "upstream:nope", "json", json)
	// each source's list: its own entry's documents, the server's, labelled by the form that reaches it
	if got := run(0, "attachment", "list", "upstream:core", "json"); !strings.Contains(got, coreDoc) || strings.Contains(got, acmeDoc) ||
		!strings.Contains(got, "upstream:core") || !strings.Contains(got, " server ") || !strings.Contains(got, "BUILD PURGED") {
		t.Fatalf("an upstream's documents: %q", got)
	}
	if got := run(0, "attachment", "list", "tenant:acme", "geo"); !strings.Contains(got, acmeDoc) || strings.Contains(got, coreDoc) ||
		!strings.Contains(got, "tenant:acme") {
		t.Fatalf("a tenant's own source's documents: %q", got)
	}
	if got := run(0, "attachment", "list", "upstream:core", "json", "-body-hash", geo); strings.Contains(got, coreDoc) {
		t.Fatalf("-body-hash: %q", got)
	}
	// a live upstream by its id: the same documents, labelled by its name
	if got := run(0, "attachment", "show", "upstream-id:"+d.coreID, "json", coreDoc); !strings.Contains(got, "source upstream:core,") ||
		!strings.Contains(got, "written by the server (os:") {
		t.Fatalf("attachment show by the id: %q", got)
	}
	// another source's document is none of this entry's
	run(1, "attachment", "show", "upstream:core", "json", acmeDoc)
	run(1, "attachment", "remove", "tenant:acme", "geo", coreDoc)
	// a document the source wrote itself (its administrators', kept to them) is listed too, its writer
	// the source
	srcDoc := sourceDocument(t, d.db, "acme", "geo", geo)
	if got := run(0, "attachment", "list", "tenant:acme", "geo"); !strings.Contains(got, srcDoc) {
		t.Fatalf("the source's own document: %q", got)
	} else {
		for _, l := range strings.Split(got, "\n") {
			if f := strings.Fields(l); len(f) > 6 && f[0] == srcDoc && (f[5] != "source" || f[6] != "administrators") {
				t.Fatalf("the source's own document: %q", l)
			}
		}
	}
	// a purged build's tombstone keeps the server's document, listed as such
	var buildID string
	for _, l := range strings.Split(run(0, "catalogue", "show", "acme", "tenant:acme", "geo"), "\n")[1:] {
		if f := strings.Fields(l); len(f) > 0 && f[0] == "1.0" {
			buildID = f[len(f)-1]
		}
	}
	run(0, "catalogue", "purge", buildID)
	purged := func(source, name, id string) string { // the document's BUILD PURGED (its title one word)
		t.Helper()
		for _, l := range strings.Split(run(0, "attachment", "list", source, name), "\n") {
			if f := strings.Fields(l); len(f) > 8 && f[0] == id {
				return f[8]
			}
		}
		t.Fatalf("%s not listed under %s %s", id, source, name)
		return ""
	}
	if got := purged("tenant:acme", "geo", acmeDoc); got != "true" {
		t.Fatalf("a purged build's document: %q", got)
	}
	if got := run(0, "attachment", "show", "tenant:acme", "geo", acmeDoc); !strings.Contains(got, "build purged:") {
		t.Fatalf("a purged build's document: %q", got)
	}
	if got := purged("upstream:core", "json", coreDoc); got != "false" {
		t.Fatalf("a live build's document: %q", got)
	}
	// every server event of the writes names the source by its form; the tenant's own source's is
	// told in acme too
	if got := run(0, "events", "list", "-server", "-kind", "attachment.add"); !strings.Contains(got, `"source":"upstream:core"`) ||
		!strings.Contains(got, `"source":"tenant:acme"`) {
		t.Fatalf("attachment.add at the server: %q", got)
	}
	if got := run(0, "events", "list", "acme", "-kind", "attachment.add"); !strings.Contains(got, acmeDoc) || strings.Contains(got, coreDoc) {
		t.Fatalf("attachment.add in acme: %q", got)
	}
	// a removed upstream: its documents by its id only
	run(0, "upstream", "remove", "core")
	run(1, "attachment", "list", "upstream:core", "json")
	if got := run(0, "attachment", "list", "upstream-id:"+d.coreID, "json"); !strings.Contains(got, coreDoc) ||
		!strings.Contains(got, "upstream-id:"+d.coreID) {
		t.Fatalf("a removed upstream's documents: %q", got)
	}
	again := d.add(0, "upstream-id:"+d.coreID, "json", json)
	run(0, "attachment", "readers", "upstream-id:"+d.coreID, "json", coreDoc)
	if got := run(0, "attachment", "show", "upstream-id:"+d.coreID, "json", coreDoc); !strings.Contains(got, "readers") ||
		!strings.Contains(got, "source upstream-id:"+d.coreID+",") {
		t.Fatalf("a removed upstream's document: %q", got)
	}
	run(0, "attachment", "administrators", "upstream-id:"+d.coreID, "json", coreDoc)
	run(0, "attachment", "remove", "upstream-id:"+d.coreID, "json", coreDoc)
	run(1, "attachment", "show", "upstream-id:"+d.coreID, "json", coreDoc)
	run(0, "attachment", "show", "upstream-id:"+d.coreID, "json", again)
	// a source's form or a usage error (no tenant is taken for a source), and an unknown id
	for _, args := range [][]string{{"attachment", "list", "core", "json"}, {"attachment", "list", "acme", "geo"},
		{"attachment", "show", "tenant:", "geo", acmeDoc}, {"attachment", "list", "upstream-id:", "json"}} {
		if got := runErr(2, args...); !strings.Contains(got, "is no source") {
			t.Fatalf("%v: %q", args, got)
		}
	}
	run(1, "attachment", "list", "upstream-id:0192f0c4-1b2a-7c3d-8e4f-0123456789ab", "json")
	run(2, "attachment", "list", "tenant:acme")
	run(2, "attachment", "show", "tenant:acme", "geo")
}

// sourceDocument writes a document a tenant's own source wrote (its administrators' on its routes, kept
// to them) about a body of its build, straight in the store (the CLI writes as the server), answering
// its id.
func sourceDocument(t *testing.T, db, tenant, name, bodyHash string) string {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	tn, err := st.GetTenant(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	a := store.Attachment{ID: store.NewID(), Source: store.TenantSource(tn.ID), PackageType: pkgtype.Default, Name: name, BodyHash: bodyHash,
		Kind: store.KindNotes, MediaType: "text/markdown", Title: "Notes", Size: 5, ContentHash: strings.Repeat("0", 64), Summary: "{}",
		WrittenBy: store.WriterSource, AttachedBy: "subject:kc|dev", Visibility: store.VisibleAdministrators}
	if err := st.InTx(ctx, store.AttachmentLock(a.Source), func(tx *store.Tx) error { return tx.InsertAttachment(ctx, &a) }); err != nil {
		t.Fatal(err)
	}
	return a.ID
}

// Spec 0053 phase 5c-4 (the coordinator's review): an entry's metadata on the server's route, any source:
// an upstream's, and a deleted tenant's, which no tenant's route reaches.
func TestAdminCatalogueMeta(t *testing.T) {
	dir := t.TempDir()
	db, cfg := filepath.Join(dir, "k.db"), filepath.Join(dir, "kista.yaml")
	if err := os.WriteFile(cfg, []byte("profile: dev\nstore: { kind: sqlite, sqlite: { path: "+db+" } }\n"+
		"tenants: { min_suspended: 0s }\nserve: { multi_tenant: true }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(want int, args ...string) string {
		t.Helper()
		var out, errw bytes.Buffer
		if code := admin(append([]string{"-config", cfg}, args...), nil, &out, &errw); code != want {
			t.Fatalf("%v: exit %d, want %d\n%s%s", args, code, want, out.String(), errw.String())
		}
		return out.String()
	}
	run(0, "migrate")
	run(0, "upstream", "add", "core", "-kind", "duckdb-core", "-platforms", "linux_amd64", "-extensions", "json")
	for _, l := range strings.Split(run(0, "upstream", "show", "core"), "\n") {
		if id, ok := strings.CutPrefix(l, "id: "); ok {
			upstreamBuild(t, db, id, "json", strings.Repeat("e", 64))
		}
	}
	if got := run(0, "catalogue", "meta", "upstream:core", "json"); !strings.Contains(got, "summary: -\n") {
		t.Fatalf("an upstream's entry: %q", got)
	}
	if got := run(0, "catalogue", "meta", "upstream:core", "json", "-summary", "JSON"); !strings.Contains(got, "summary: JSON\n") ||
		!strings.Contains(got, "set: ") {
		t.Fatalf("an upstream's entry written: %q", got)
	}
	run(0, "tenant", "create", "gone")
	withdrawable(t, db, "gone", "geo", "1.0")
	run(0, "catalogue", "meta", "tenant:gone", "geo", "-summary", "Geo")
	run(0, "tenant", "suspend", "gone")
	run(0, "tenant", "delete", "gone", "-confirm", "gone")
	run(0, "tenant", "reap", "gone", "-force")
	if got := run(0, "catalogue", "meta", "tenant:gone", "geo"); !strings.Contains(got, "summary: Geo\n") {
		t.Fatalf("a deleted tenant's entry: %q", got)
	}
	if got := run(0, "catalogue", "meta", "tenant:gone", "geo", "-summary", "Geo kept"); !strings.Contains(got, "summary: Geo kept\n") {
		t.Fatalf("a deleted tenant's entry written: %q", got)
	}
	run(1, "catalogue", "meta", "tenant:nope", "geo")
}

// Spec 0053 phase 5c-4 (the coordinator's review): one grammar: a malformed source is a usage error in
// every command that takes one, as an argument or as -source; an unknown attachment command is said so
// before its arguments are read.
func TestSourceArguments(t *testing.T) {
	d := newServerDocs(t)
	d.run(0, "channel", "create", "acme/prod", "-kind", "signed")
	for _, args := range [][]string{
		{"catalogue", "meta", "core", "json"}, {"catalogue", "take-back", "core", "json", "1.0", "-reason", "x"},
		{"catalogue", "lift", "core", "json", "1.0"}, {"catalogue", "show", "acme", "core", "json"}, {"catalogue", "take-backs", "-source", "core"},
		{"catalogue", "list", "acme", "-source", "core"}, {"channel", "follow", "acme/prod", "core"}, {"channel", "unfollow", "acme/prod", "core"},
		{"channel", "source", "acme/prod", "json", "-set", "core"},
		{"release", "place", "acme/prod", "-name", "json", "-source", "core", "-version", "1.0"},
		{"license", "list", "acme", "-source", "core"}, {"license", "import", "acme", "x.lic", "-source", "tenant"},
		{"license", "list", "-server", "-source", "upstream:"}, {"attachment", "list", "core", "json"},
		{"documents", "set", "acme", "core", "json"}, {"documents", "clear", "acme", "upstream-id:", "json"},
	} {
		if got := d.runErr(2, args...); !strings.Contains(got, "is no source") {
			t.Errorf("%v: %q", args, got)
		}
	}
	if got := d.runErr(2, "attachment", "feedable", "acme", "geo"); strings.Contains(got, "is no source") {
		t.Errorf("an unknown attachment command: %q", got)
	}
	// -source, well formed, where a subcommand takes none: a flag another subcommand takes
	for _, args := range [][]string{{"catalogue", "add", "acme", d.sbom, "-name", "geo", "-source", "tenant:acme"},
		{"catalogue", "show", "acme", "tenant:acme", "geo", "-source", "tenant:acme"},
		{"catalogue", "meta", "tenant:acme", "geo", "-source", "tenant:acme"},
		{"catalogue", "lift", "tenant:acme", "geo", "1.0", "-source", "tenant:acme"},
		{"catalogue", "purge", "b", "-source", "tenant:acme"}, {"catalogue", "sources", "acme", "-source", "tenant:acme"},
		{"license", "verify", d.sbom, "-key", d.sbom, "-source", "tenant:acme"}} {
		d.run(2, args...)
	}
}

// Spec 0053 phase 5c-4: a tenant's visibility rows (documents list, set and clear), as their routes:
// any source in any form, a removed one by its id; documents.set and documents.clear told in the
// tenant, at the server and in the source's tenant; the rows listed past a page.
func TestAdminDocuments(t *testing.T) {
	d := newServerDocs(t)
	run, runErr := d.run, d.runErr
	run(0, "documents", "set", "beta", "upstream:core", "json")
	if got := runErr(0, "documents", "set", "beta", "upstream-id:"+d.coreID, "json"); !strings.Contains(got, "sees the entry's documents already") ||
		strings.Contains(got, "admin documents set") {
		t.Fatalf("a row set again: %q", got)
	}
	run(0, "documents", "set", "beta", "tenant:acme", "geo")
	run(0, "documents", "set", "beta", "tenant:acme", "geo", "-type", "duckdb_extension") // the default type: the same row
	run(1, "documents", "set", "beta", "tenant:acme", "geo", "-type", "nope")
	rows := func(tenant string) []string {
		t.Helper()
		lines := strings.Split(strings.TrimSpace(run(0, "documents", "list", tenant)), "\n")
		if strings.Join(strings.Fields(lines[0]), " ") != "SOURCE NAME TYPE SET BY SET AT" {
			t.Fatalf("documents list %s: %q", tenant, lines)
		}
		var out []string
		for _, l := range lines[1:] {
			f := strings.Fields(l)
			out = append(out, strings.Join(f[:3], " ")+" "+strings.SplitN(f[3], ":", 2)[0])
		}
		return out
	}
	coreRow := "upstream:core json duckdb_extension os"
	if got := fmt.Sprint(rows("beta")); got != "[tenant:acme geo duckdb_extension os "+coreRow+"]" &&
		got != "["+coreRow+" tenant:acme geo duckdb_extension os]" {
		t.Fatalf("documents list: %s", got)
	}
	if got := rows("acme"); len(got) != 0 {
		t.Fatalf("another tenant's rows: %v", got)
	}
	// the events: in the tenant, at the server naming it, and in the source's tenant naming it
	if got := run(0, "events", "list", "beta", "-kind", "documents.set"); strings.Count(got, "documents.set") != 2 {
		t.Fatalf("documents.set in beta: %q", got)
	}
	if got := run(0, "events", "list", "-server", "-kind", "documents.set"); strings.Count(got, `"tenant":"beta"`) != 2 {
		t.Fatalf("documents.set at the server: %q", got)
	}
	if got := run(0, "events", "list", "acme", "-kind", "documents.set"); strings.Count(got, "documents.set") != 1 ||
		!strings.Contains(got, `"source":"tenant:acme"`) || !strings.Contains(got, `"tenant":"beta"`) {
		t.Fatalf("documents.set in the source's tenant: %q", got)
	}
	// a removed upstream's row, listed and cleared by its id
	run(0, "upstream", "remove", "core")
	if got := fmt.Sprint(rows("beta")); !strings.Contains(got, "upstream-id:"+d.coreID+" json") {
		t.Fatalf("a removed upstream's row: %s", got)
	}
	run(1, "documents", "clear", "beta", "upstream:core", "json")
	run(0, "documents", "clear", "beta", "upstream-id:"+d.coreID, "json")
	run(1, "documents", "clear", "beta", "upstream-id:"+d.coreID, "json") // none left
	if got := run(0, "events", "list", "beta", "-kind", "documents.clear"); !strings.Contains(got, `"source":"upstream-id:`+d.coreID+`"`) {
		t.Fatalf("documents.clear: %q", got)
	}
	// past a page: every row once, by the stored source's keyset
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, d.db)
	if err != nil {
		t.Fatal(err)
	}
	beta, err := st.GetTenant(ctx, "beta")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InTx(ctx, "", func(tx *store.Tx) error {
		for i := range 501 {
			r := store.TenantDocuments{TenantID: beta.ID, PackageType: pkgtype.Default, Source: store.UpstreamSource(d.coreID),
				Name: fmt.Sprintf("n%03d", i), SetBy: "os:1:t"}
			if _, err := tx.SetTenantDocuments(ctx, &r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	got := rows("beta")
	seen := map[string]bool{}
	for _, r := range got {
		if seen[r] {
			t.Fatalf("a row twice: %s", r)
		}
		seen[r] = true
	}
	if len(got) != 502 || !seen["upstream-id:"+d.coreID+" n500 duckdb_extension os"] || !seen["tenant:acme geo duckdb_extension os"] {
		t.Fatalf("%d rows past a page: %v", len(got), got[len(got)-3:])
	}
	// usage, and what the service refuses
	run(2, "documents", "list")
	run(2, "documents", "list", "beta", "-type", "duckdb_extension") // every type's rows
	run(2, "documents", "list", "beta", "-type", "")                 // even an empty one
	run(2, "documents", "set", "beta", "upstream:core")
	run(2, "documents", "show", "beta")
	if got := runErr(2, "documents", "set", "beta", "acme", "geo"); !strings.Contains(got, "is no source") {
		t.Fatalf("a tenant for a source: %q", got)
	}
	run(1, "documents", "list", "nope")
	run(1, "documents", "set", "nope", "tenant:acme", "geo")
	run(1, "documents", "set", "beta", "tenant:nope", "geo")
	run(1, "documents", "set", "beta", "tenant:acme", "Not-A-Name")
}
