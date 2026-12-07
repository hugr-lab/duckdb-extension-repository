package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/app"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/icon"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/repoindex"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
)

const repoUsage = `usage: kista repo index -dir <tree> -key <key file> [-meta <file>] [-revoked <file>]
       kista repo index -config <file|env:NAME> -dir <tree> -key <signer reference> [-meta ...] [-revoked ...]

Writes the index of a static repository (spec 0050): a tree of signed extension files served by a
web server or an object store, so that a kista mirrors it with its descriptions and revocations.
No server, no database, no previous output: each run computes everything from the tree.

  -dir      the tree, as the repository's prefix serves it, in DuckDB's layouts:
              <duckdb version>/<platform>/<name>.duckdb_extension[.gz]
              <name>/<version>/<duckdb version>/<platform>/<name>.duckdb_extension[.gz]
  -key      the tree's one key: an unencrypted RSA-2048 private key file (PEM, mode 0600) or,
            with -config, a signer reference (file:<name>, <source>:<key>). Every extension must
            already carry its signature (this command signs no extension), and it signs the
            index. .well-known/duckdb-extension-repo.json is written with it when the tree has
            none, and must list it otherwise.
  -config   a kista configuration (a file, or env:NAME for a variable holding it), read for its
            signers block alone: -key is then a reference into it, resolved as a channel key's
            registration resolves one (a vault or a KMS signs the index). No database is opened.
  -meta     YAML by name: summary, docs, homepage, repository, license, icon (a path to a PNG,
            relative to this file). Checked as a server checks an administrator's write, with the
            defaults of its metadata settings (a summary of 160 characters, a licence of 100, a
            URL of 400 bytes, a square icon of 64 to 512 pixels and 256 KiB).
  -revoked  YAML list of the builds taken back: name, version, platform, body_hash, state
            (withdrawn, blocked or yanked), reason. Their files must be gone from the tree.

It writes <name>.info.json beside each build, -/index/<name>.info.json per name, an icon as
-/artifacts/<name>/<sha256>, and the signed root -/index.info.json, and prints the files written
in the order to upload them: artifacts and infos, then parts, the root last.`

// repoCmd is the static repository's tool (spec 0050): no server configuration, no database.
func repoCmd(args, env []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "index" {
		fmt.Fprintln(stderr, repoUsage)
		return 2
	}
	fl := flag.NewFlagSet("kista repo index", flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	dir := fl.String("dir", "", "")
	key := fl.String("key", "", "")
	cfgPath := fl.String("config", "", "")
	meta := fl.String("meta", "", "")
	revoked := fl.String("revoked", "", "")
	if err := fl.Parse(args[1:]); err != nil || *dir == "" || *key == "" || fl.NArg() != 0 {
		fmt.Fprintln(stderr, repoUsage)
		return 2
	}
	ctx := context.Background()
	sg, err := repoSigner(ctx, *cfgPath, *key, env)
	if err != nil {
		fmt.Fprintln(stderr, "kista repo index:", err)
		return 1
	}
	// no server, so no metadata settings: their defaults
	res, err := repoindex.Run(ctx, repoindex.Options{Dir: *dir, Signer: sg, Meta: *meta, Revoked: *revoked,
		MaxBody: maxExtensionSize,
		Limits: release.MetaLimits{SummaryMax: config.DefaultSummaryMax, LicenseMax: config.DefaultLicenseMax, URLMax: config.DefaultURLMax,
			Icon: icon.Limits{MaxBytes: int64(config.DefaultIconMaxSize), MinSide: config.DefaultIconMinSide, MaxSide: config.DefaultIconMaxSide}}})
	if err != nil {
		fmt.Fprintln(stderr, "kista repo index:", err)
		return 1
	}
	for _, f := range res.Files {
		fmt.Fprintln(stdout, f)
	}
	fmt.Fprintf(stderr, "kista repo index: %d builds of %d names, signed by %s\n", res.Builds, res.Names, res.Key)
	return 0
}

// repoSigner opens the tree's key: a key file, or with a configuration a signer reference, resolved
// by the configuration's key sources and proved as a channel key's registration proves one
// (keys.Service.Add). Nothing else of the configuration is used: no database is opened.
func repoSigner(ctx context.Context, cfgPath, key string, env []string) (signer.Signer, error) {
	if cfgPath == "" {
		sg, err := signer.OpenFile(key)
		if errors.Is(err, fs.ErrNotExist) && strings.Contains(key, ":") {
			err = fmt.Errorf("%w (a signer reference is resolved by a configuration's signers block: give -config <file|env:NAME>)", err)
		}
		return sg, err
	}
	cfg, err := config.Load(cfgPath, env)
	if err != nil {
		return nil, err
	}
	reg, err := app.KeySources(cfg)
	if err != nil {
		return nil, err
	}
	sg, err := reg.Open(ctx, key)
	if err != nil {
		return nil, err
	}
	if err := extfile.CheckKey(sg.Public()); err != nil {
		return nil, err
	}
	if err := keys.Probe(ctx, sg); err != nil {
		return nil, err
	}
	return sg, nil
}
