package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/app"
	"github.com/hugr-lab/duckdb-extension-repository/internal/attachment"
	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bootstrap"
	"github.com/hugr-lab/duckdb-extension-repository/internal/bundle"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/icon"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
)

const adminUsage = `usage: kista admin -config <file|env:NAME> <command> ...

  migrate                                         apply pending migrations
  check                                           verify the schema without changing it
  backup <file>                                   consistent copy of a SQLite store
  bootstrap [-dry-run] [-adopt] [-accept] [-rearm]   apply the config's bootstrap section once (spec 0020):
                                                  -dry-run prints the plan (reading signers, issuers and upstreams);
                                                  -adopt creates in an existing tenant;
                                                  -accept takes a changed section as applied; -rearm forgets it was applied
  tenant create <name> [-display-name …]
  tenant list [-state active,suspended,deleting,deleted]   every state but deleted by default
  tenant show <name>                              its record; a deleting one's progress and keys to retire
  tenant suspend|resume <name>
  tenant limits <name> [-channels …]              the tenant's limits (spec 0038): what is set, in force and used;
                                                  -channels sets one: a number, 0 (none), unlimited, or default
                                                  (the configuration's limits:)
  tenant retention <name> [-keep N|none] [-grace d|none]
                                                  the tenant's default retention (spec 0042) for its signed channels
                                                  without their own; none clears the field (no retention by default)
  tenant delete <name> -confirm <name>            a tenant suspended for tenants.min_suspended (spec 0019)
  tenant reap <name> [-force]                     remove a deleting tenant's rows here, after the settle period;
                                                  -force: now, when no kista serve or other command runs
  tenant audience add|remove <tenant> <audience>   assign a token audience (server-wide)
  tenant audience list <tenant>
  issuer add <tenant> -name <n> -url <issuer> [-jwks-uri u] [-alg A]... [-require claim=value]...
         [-roles-claim path] [-groups-claim path] [-client-claim path] [-max-lifetime 24h]
         a claim path is keys joined by dots (realm_access.roles), or a JSON array of keys when a
         key has dots of its own: '["https://example.com/roles"]' 
  issuer list <tenant>
  issuer remove <tenant> <name>                   removes its grants too
  issuer console <tenant> <name> (-client-id <id> [-scopes a,b] [-audience a] [-audience-parameter p] | -remove)
                  the administration console's public client at the issuer (spec 0015)
  grant add <tenant> -principal kind:issuer|value -verb install|admin|promote|audit... [-channel c]
            [-extension x | -extension-group g] [-type t]   a package type (spec 0034): a name's defaults to
                                                  duckdb_extension, a grant without one to * (every type)
  grant list <tenant> [-extension-group g] [-extension x [-type t]]
  grant remove <tenant> <grant-id>
  attachment add <tenant> <extension> <file|-> -body-hash <h> -kind <k> -media-type <t> -title <t> [-supersedes <id>]
                  a document about a body of the tenant's own source (spec 0011): sbom, vulnerabilities,
                  review, provenance, notes, report; written as the server (the CLI acts as the OS)
  attachment list <tenant> <extension> [-body-hash <h>]   the documents the tenant sees (spec 0053)
  attachment show <tenant> <extension> <id> [-content]
  attachment readers|administrators|remove <tenant> <extension> <id>
                                                  every attachment command takes [-type t]: the name's package type
  extension-group add <tenant> <group> [-description …]   a named set of extension names (spec 0017)
  extension-group list <tenant>
  extension-group show <tenant> <group>          the group, its members, its grants
  extension-group description <tenant> <group> <text>
  extension-group remove <tenant> <group>        refused while a grant names it
  extension-group members <tenant> <group> [-add a,b,…] [-remove c,…] [-type t]   lists them without -add/-remove;
                                                  members are (type, name): -type names the names' type
  version add <name> -kind release|dev [-c-api v1.5.6]...  one maximum C API per major
  version c-api <name> -c-api v2.0.0                       add a major's maximum C API
  version list
  channel create <tenant>/<channel> -kind signed|passthrough [-type t] [-upstream <name>]
                                                  -type: the package type it serves, never changed (spec 0034;
                                                  default duckdb_extension, a passthrough channel's); -upstream:
                                                  the duckdb-core upstream a passthrough channel follows (spec 0053:
                                                  an eager mirror or a bundle-mode one, public, the server's)
  channel versions <tenant>/<channel> [-add v]... [-remove v]...
  channel source <tenant>/<channel> [<name> [-set <source>] [-mode auto|manual] | -clear]
                                                  a name's source in the channel (spec 0031):
                                                  tenant:<a tenant> or upstream:<name> (spec 0053: any tenant's own
                                                  source; any upstream, the server's); only it is served
  channel follow <tenant>/<channel> [<source> [-mode auto|manual]]
                                                  follow a whole source (spec 0033; spec 0053: any tenant's own
                                                  source, any upstream, the server's): its names the channel has
                                                  no rule for are taken, each new version placed (auto, a new
                                                  follow's default) or left to an administrator (manual); -mode
                                                  changes a follow's; a passthrough channel with no follow (none
                                                  chosen at its creation, or its upstream removed) follows a
                                                  public eager or bundle-mode duckdb-core upstream (a tenant
                                                  administrator's); without a source, the follows
  channel unfollow <tenant>/<channel> <source>   stop following it; what it placed stays
  channel hold <tenant>/<channel> [<duration>]   the channel's hold (spec 0033): an automatic placement waits
                                                  until an entry's arrival plus it (24h, 2d; 0 for none)
  channel order <tenant> [-type t] [<channel> <channel>... | -clear]
                                                  the channels' order (spec 0043, for the console's display
                                                  only): without channels, prints it; with them, sets that
                                                  chain of the type (the whole order); -clear clears it
  channel list <tenant>
  channel retention <tenant>/<channel> [-keep N|default|none] [-grace d|default]
                                                  the channel's retention (spec 0042): the newest N versions of each
                                                  name per DuckDB version kept, the others retired and purged after
                                                  the grace; default: the tenant's, none: no retention here;
                                                  prints the rule, the rule in force and the pins
  channel retention-plan <tenant>/<channel>       what the next retention pass would retire and purge
  channel pin <tenant>/<channel> <name> <version> [-duckdb-version v] -reason <text>
                                                  keep a version (in one DuckDB version, or every one) whatever the rule
  channel unpin <tenant>/<channel> <pin-id>
  channel retire-line <tenant>/<channel> <duckdb-version> [-name n]
                                                  retire what only that DuckDB version keeps, current and pinned
                                                  versions included (the version need not be served any more)
  retention run [<tenant>[/<channel>]] [-apply]  the retention pass now: a dry run printing each channel's plan
                                                  unless -apply
  key check -signer <ref>                         open a key, check it, sign a probe; stores nothing
  key add <tenant>/<channel> -signer <ref> [-active]
  key list <tenant>/<channel>
  key activate <tenant>/<channel> <key-id|fingerprint> [-force]
  key retire <tenant>/<channel> <key-id|fingerprint> [-force]
  key events <tenant>/<channel>
  key resign <tenant>/<channel>                   sign releases with the active key; move the serving key
  release list <tenant>/<channel> [-name <name>]
  release yank|deprecate|activate|current|public|private <tenant>/<channel> <release-id>
  release restore <tenant>/<channel> <release-id>   a retired release back to its state before (spec 0042):
                  until the next pass unless the rule or a pin keeps it; pin what must stay
                  (channel pin, a channel administrator's act)
  release purge <tenant>/<channel> <release-id> [-force]
                  delete a yanked or retired release for good; its slot stays taken (-force while gc.interval is 0)
  release place <tenant>/<channel> -name <name> -source <source> -version <v> [-private] [-not-current] [-type t]
                  place a version's builds from the catalogue (spec 0033; spec 0053: the name's rule is
                  manual where it had none); later builds of it follow (-type: the builds' package type,
                  the channel's when left out; another is refused)
  catalogue list <tenant> [-source <source>] [-name <name>] [-type t]
                                                  the catalogue, every source's (spec 0053): their names and versions,
                                                  and the tenant's channels whose rule takes them (spec 0033)
  catalogue sources <tenant>                      the sources the tenant reads (spec 0053): those with a build, every
                                                  upstream (the server's), and its own source (OWN true); a source not
                                                  listed is still named by its form
  catalogue show <tenant> <source> <name> [-type t]   an entry's versions, builds and where each is released
  catalogue add <tenant> <file|-> -name <name> [-private] [-type t]
                                                  put the tenant's own build into the catalogue (its source,
                                                  tenant:<tenant>): placed by the channels whose rules or
                                                  follows take it, or by hand (release place)
  catalogue purge <build-id> [-drop-releases]     purge a build of any source no release holds (spec 0053): its body goes,
                                                  its slot stays taken (the same body published again revives it);
                                                  -drop-releases purges a taken-back build's dead releases first
  catalogue take-back <source> <name> <version> -reason <text> [-type t]
                                                  take back a version of a source (tenant:<tenant>, upstream:<name>,
                                                  a removed upstream's upstream-id:<id>; spec 0053): served and
                                                  placed nowhere from then on, in every tenant, and no build of it
                                                  arrives again from that source
  catalogue take-backs [-source <source>] [-name <name>] [-type t]
                                                  the take-backs of every source: a row per build of a version taken
                                                  back and one for the version
  catalogue lift <source> <name> <version> [-type t]
                                                  lift a version's take-back (the server's alone): its builds are served
                                                  again and placed by the rules that never placed them, and an
                                                  upstream's version is fetched again
  catalogue meta [<tenant>] <source> <name> [-summary <text>] [-icon <file.png>] [-docs <url>] [-homepage <url>]
                 [-repository <url>] [-license <text>] [-clear-summary] [-clear-icon] [-clear-docs] [-clear-homepage]
                 [-clear-repository] [-clear-license] [-type t]
                                                  an entry's metadata: its icon and summary (spec 0036), its links
                                                  and its licence text (spec 0050): without a flag, printed; a
                                                  member not named keeps its value; without a tenant, the
                                                  server's, of any source (an upstream's, a deleted
                                                  tenant's: spec 0053 phase 5b-6). It reads, then
                                                  writes the whole metadata: a text member someone
                                                  else changed between the two is overwritten (only
                                                  the icon is guarded, by its hash)
  tenant publisher-key add <tenant> <file.pub|-> [-expires <365d|RFC 3339>]
                   register a public SSH key (ssh-ed25519 or ecdsa-sha2-nistp256) on the tenant: a request it
                   signs publishes as the tenant, into its own source (spec 0023; spec 0053)
  tenant publisher-key list <tenant>
  tenant publisher-key remove <tenant> <key-id> [-take-back-since <RFC 3339 time>]
                                                  -take-back-since: take back every version of the tenant's own
                                                  source it published at or after the time (a stolen key; spec
                                                  0053 phase 5b-1)
  upstream add <name> -kind duckdb-core|duckdb-community|repository   the server's (spec 0053: any tenant's
               channels follow it or rule its names)
               -platforms <p,...> [-extensions <name,...|*>] [-prefix <https://...> -keys <sha256:...,...>] [-public]
               [-mode mirror|pull-through|bundle] [-fetch eager|lazy] [-credential <name>]
               [-duckdb-versions <v,...>]   its matrix's DuckDB versions (spec 0053: default the server's registered ones)
  upstream duckdb-versions <name> <v,...|->       the upstream's own DuckDB versions (- for the server's)
  upstream names <name>                           the names a mirror's "*" took from its kista remote (spec 0039)
  upstream fetch <name> eager|lazy                a mirror's fetch mode (spec 0032): lazy fetches the cells asked for
                                                  and its eager entries; sync fetches the whole matrix
  upstream credential <name> <credential|->       a private upstream's credential: a file entry's name or a
                                                  credential row's (spec 0053 phase 5b-4) (- clears it)
  upstream credentials                            the server's credentials: the file's entries (names, prefixes),
                                                  then the rows with the upstreams that name each
  upstream list
  upstream show|remove|pause|resume|public|private <name>
  upstream sync <name> [-dry-run]                 a running kista serve takes the run
  upstream cells <name> [-outcome <outcome>]      a lazy upstream's -outcome not_asked: offered, not fetched
  upstream licenses <name> [-sync]                the upstream's last licence relay (spec 0012); -sync asks for one now
  upstream extension add <name> <extension> [-versions <v,...>] [-eager]
  upstream extension remove <name> <extension>
  upstream platform|key add|remove <name> <platform|fingerprint>
  license keys <tenant> [<name>] [-source s] [-type t]   the live licence keys of the catalogue's builds in the tenant, by name, each
                                                  with the entries it is live for and their builds declaring
                                                  it: what an import into each accepts (spec 0035)
  license list <tenant> [-source s] [-type t]      the licences the tenant may serve: its own (LEVEL tenant) and
                                                  the server rows (LEVEL server: relayed, or brought by a bundle;
                                                  spec 0053), its own first, served while it counts
  license show|token <tenant> <name> [-source s] [-type t]   a licence's claims and state, or its token as
                                                  received; -source: the licence's entry, where the extension
                                                  has licences in several (spec 0035)
  license import <tenant> <file|-> -source s [-replace] [-type t]   store a licence (a compact JWS) under the
                                                  extension it names, in the catalogue entry -source names
                                                  (upstream:<name>, tenant:<tenant> or a removed
                                                  upstream's upstream-id:<id>), verified against that entry's live keys;
                                                  -replace replaces the licence stored there; -type: its
                                                  package type (spec 0034), duckdb_extension by default
  license remove|public|private <tenant> <name> -source s [-type t]   -source: the licence's entry (a removed
                                                  upstream's id form for remove); the tenant's own rows only
  license list -server [-source upstream:<name>] [-type t]   the server rows: licences the relay and bundles
                                                  brought, served by every tenant whose channel serves the entry
  license remove|public|private -server <name> -source upstream:<name> [-type t]   a server row removed, or made
                                                  public or private in every tenant serving it
  license verify <file|-> -key <pem>              check a licence offline against a public key
  events list [-server] [-kind <k>] [-subject <prefix>] [-actor <a>] [-since <RFC 3339>] [-limit <n>]
              [-follow] [-format table|jsonl] [<tenant>]          the event buffer (spec 0010), newest first
  bundle plan [-upstream <name,...>] [-licenses [-license-holder <sub>]] [-o <plan.json>]
           what the server's bundle-mode upstreams ask for (spec 0014); -licenses asks for the licences of the
           names whose files come
  bundle import <file|-|blob:default/imports/<name>> [-upstream <name,...>] [-dry-run]
                                                              take a signed bundle into the server's bundle-mode upstreams
  bundle export -plan <plan.json> (-key <key.pem> | -unsigned) -o <out> [-sync] [-private <prefix>]... [-licenses]
                                                              a bundle answering a site's plan, from the server's mirrors
                                                              or the channels its prefixes name (<public_url>/<tenant>/<channel>,
                                                              or <public_url>/<channel> on a single-tenant server);
                                                              -licenses carries the licences the plan asks for
  bundle list [-limit <n>]                                    the server's bundle imports, the newest first
  bundle show <import id>                                     one import: its manifest, bundle key and counts
  bundle reset <upstream>                                     clear an upstream's bundle mark (it takes older bundles)
  block add <tenant> <body-hash> -reason <text>   ban a body tenant-wide: its releases are yanked
  block list <tenant>
  block remove <tenant> <body-hash>
  wellknown <tenant>/<channel>
  blob check                                      pin and check the storage domain
  blob verify [-full [-mark] [-unmark]] [-concurrency <n>]
                                                  every stored body present and of its length (spec 0018);
                                                  -full reads every chunk; -mark marks what a reader would
                                                  (served 503 until the body is committed again); -unmark
                                                  clears the mark of a body found intact
  blob gc [-apply] [-force]                       collect storage garbage (spec 0016): a dry run unless -apply;
                                                  -apply needs -force while gc.interval is 0 (replicas maybe older)
`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// stdin is what "-" reads (tests replace it).
var stdin io.Reader = os.Stdin

// admin runs `kista admin`. It is the server administrator's CLI: it runs as the service's OS user,
// with the service's config, and calls the same services the HTTP API will.
func admin(args, env []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("kista admin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file, or env:NAME for a variable holding it")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if len(rest) == 0 || rest[0] == "help" || *cfgPath == "" {
		fmt.Fprint(stderr, adminUsage)
		return 2
	}
	cfg, err := config.Load(*cfgPath, env)
	if err != nil {
		fmt.Fprintln(stderr, "kista admin:", err)
		return 1
	}
	for _, w := range cfg.Warnings() {
		fmt.Fprintln(stderr, "kista admin: WARNING:", w)
	}
	if cfg.Profile == config.ProfileDev {
		fmt.Fprintln(stderr, "kista admin: WARNING: profile dev")
	}
	ctx := context.Background()
	if rest[0] == "migrate" || rest[0] == "check" {
		c := cfg
		c.Store.Migrate = map[string]string{"migrate": "auto", "check": "check"}[rest[0]]
		s, err := app.OpenStore(ctx, c)
		if err != nil {
			fmt.Fprintln(stderr, "kista admin:", err)
			return 1
		}
		defer s.Close()
		// spec 0051: a single-tenant server's tenant, made on a fresh store
		if rest[0] == "migrate" {
			made, err := app.FreshTenant(ctx, cfg, s)
			if err != nil {
				fmt.Fprintln(stderr, "kista admin:", err)
				return 1
			}
			if made {
				fmt.Fprintf(stderr, "admin tenant create %s (a fresh store: the single-tenant server's tenant) by %s\n", cfg.DefaultTenant(), authz.Bootstrap)
			}
		}
		fmt.Fprintln(stdout, "schema ok")
		return 0
	}
	s, err := app.OpenStore(ctx, cfg)
	if err != nil {
		fmt.Fprintln(stderr, "kista admin:", err)
		return 1
	}
	defer s.Close()
	svc, err := app.NewServices(cfg, s, authz.ServerAdmin{})
	if err != nil {
		fmt.Fprintln(stderr, "kista admin:", err)
		return 1
	}
	a := &adminCmd{in: stdin, cfg: cfg, svc: svc, actor: authz.OSActor(), out: stdout, errw: stderr}
	if err := a.dispatch(ctx, rest); err != nil {
		if errors.Is(err, errUsage) {
			if err != errUsage { // a usage error with its words: they first
				fmt.Fprintln(stderr, "kista admin:", err)
			}
			fmt.Fprint(stderr, adminUsage)
			return 2
		}
		fmt.Fprintln(stderr, "kista admin:", err)
		return 1
	}
	return 0
}

var errUsage = errors.New("usage")

type adminCmd struct {
	in    io.Reader
	cfg   config.Config
	svc   *app.Services
	actor authz.Actor
	out   io.Writer
	errw  io.Writer
}

// logf prints the one-line record of an admin action (spec 0010 moves these to the audit log).
func (a *adminCmd) logf(format string, args ...any) {
	fmt.Fprintf(a.errw, "admin "+format+" by %s\n", append(args, a.actor)...)
}

func splitPath(p string) (string, string, error) {
	t, c, ok := strings.Cut(p, "/")
	if !ok || t == "" || c == "" {
		return "", "", fmt.Errorf("%w: %q is not <tenant>/<channel>", errUsage, p)
	}
	return t, c, nil
}

// flags parses flags that may come after positional arguments.
func flags(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, errUsage
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos, args = append(pos, args[0]), args[1:]
	}
}

// catalogueValueFlags are the catalogue command's flags that take a value (the others are boolean).
var catalogueValueFlags = append([]string{"source", "name", "type", "reason", "icon"}, metaTextFlags...)

// positionals are args without their flags: a flag named in valued takes the next argument as its
// value unless it is written -flag=value; any other flag is boolean.
func positionals(args, valued []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		f, ok := strings.CutPrefix(args[i], "-")
		if !ok || f == "" {
			out = append(out, args[i])
			continue
		}
		f = strings.TrimPrefix(f, "-")
		if !strings.Contains(f, "=") && slices.Contains(valued, f) {
			i++ // its value
		}
	}
	return out
}

// upstreamValueFlags and bundleValueFlags are the upstream and bundle commands' flags that take a
// value.
var (
	upstreamValueFlags = []string{"kind", "platforms", "extensions", "prefix", "keys", "outcome", "mode", "credential", "fetch",
		"duckdb-versions", "versions"}
	bundleValueFlags = []string{"upstream", "o", "limit", "plan", "key", "license-holder", "private"}
)

// serverForms are the positionals each upstream and bundle command takes since spec 0053 phase 5b-6
// (upstreams and bundles are the server's: no tenant), with its usage.
var serverForms = map[string]struct {
	n     int
	usage string
}{
	"upstream add": {1, "upstream add <name> -kind ..."}, "upstream list": {0, "upstream list"},
	"upstream show": {1, "upstream show <name>"}, "upstream remove": {1, "upstream remove <name>"},
	"upstream pause": {1, "upstream pause <name>"}, "upstream resume": {1, "upstream resume <name>"},
	"upstream public": {1, "upstream public <name>"}, "upstream private": {1, "upstream private <name>"},
	"upstream names": {1, "upstream names <name>"}, "upstream sync": {1, "upstream sync <name>"},
	"upstream cells": {1, "upstream cells <name>"}, "upstream licenses": {1, "upstream licenses <name>"},
	"upstream credential": {2, "upstream credential <name> <credential|->"}, "upstream fetch": {2, "upstream fetch <name> eager|lazy"},
	"upstream duckdb-versions": {2, "upstream duckdb-versions <name> <v,...|->"},
	"upstream extension":       {3, "upstream extension add|remove <name> <extension>"},
	"upstream platform":        {3, "upstream platform add|remove <name> <platform>"},
	"upstream key":             {3, "upstream key add|remove <name> <fingerprint>"},
	"bundle plan":              {0, "bundle plan"}, "bundle import": {1, "bundle import <file|-|blob:...>"},
	"bundle export": {0, "bundle export -plan <plan.json> ..."}, "bundle list": {0, "bundle list"},
	"bundle show": {1, "bundle show <import id>"}, "bundle reset": {1, "bundle reset <upstream>"},
}

// tenantForm names an upstream or bundle command given the tenant it took before spec 0053 phase 5b-6
// (one positional more than its server form; and bundle import's -any-tenant); "" otherwise.
func tenantForm(args []string) string {
	sf, ok := serverForms[args[0]+" "+args[1]]
	if !ok {
		return ""
	}
	valued := upstreamValueFlags
	if args[0] == "bundle" {
		valued = bundleValueFlags
		if slices.ContainsFunc(args[2:], func(f string) bool { return strings.TrimLeft(f, "-") == "any-tenant" }) {
			return "bundle import -any-tenant was removed (spec 0053 phase 5b-6): an import is the server's, and a plan's tenant informs only"
		}
	}
	if len(positionals(args[2:], valued)) != sf.n+1 {
		return ""
	}
	return args[0] + " " + args[1] + " takes no tenant (spec 0053 phase 5b-6: upstreams and bundles are the server's): " + sf.usage
}

// removedCommand names what replaces a command or a flag spec 0053 phases 4d, 5a and 5b removed (a
// usage error, that line first); "" when args name none.
func removedCommand(args []string) string {
	if len(args) == 1 && args[0] == "publisher" { // spec 0053 phase 5a-3
		return "publisher was removed (spec 0053 phase 5a): the tenant publishes as itself; its keys are " +
			"tenant publisher-key add|list|remove <tenant>"
	}
	if len(args) >= 1 && args[0] == "client-key" { // spec 0053 phase 5b-4
		return "client-key was removed (spec 0053 phase 5b-4): the server has one client key, the setting upstreams.client_key " +
			"(a signer reference); its public key is GET /api/v1/credentials/client-key"
	}
	if len(args) < 2 {
		return ""
	}
	if why := tenantForm(args); why != "" {
		return why
	}
	switch args[0] + " " + args[1] {
	case "catalogue purge": // spec 0053 phase 5b-1: a build's id names it server-wide
		if len(positionals(args[2:], catalogueValueFlags)) == 2 {
			return "catalogue purge <tenant> <build-id> was removed (spec 0053 phase 5b-1): catalogue purge <build-id> " +
				"[-drop-releases] (a build's id names it server-wide)"
		}
	case "catalogue withdraw": // spec 0053 phase 5b-1
		return "catalogue withdraw was removed (spec 0053 phase 5b-1): catalogue take-back <source> <name> <version> -reason <text> " +
			"(source tenant:<tenant> or upstream:<name>); catalogue lift <source> <name> <version> lifts it"
	case "upstream revocations", "upstream revocation": // spec 0053 phase 5b-1 (the owner's)
		return args[0] + " " + args[1] + " was removed (spec 0053 phase 5b-1): a remote's revocations are never read or applied; " +
			"catalogue take-back <source> <name> <version> -reason <text> takes a version back, catalogue lift <source> <name> <version> lifts it"
	case "release add":
		return "release add was removed (spec 0053 phase 4d): catalogue add <tenant> <file> -name <name>, " +
			"then release place <tenant>/<channel> -name <name> -source tenant:<tenant> -version <v>"
	case "release promote":
		return "release promote was removed (spec 0053 phase 4d): release place <tenant>/<channel> -name <name> -source <source> -version <v> " +
			"(a holder of promote places what the channel's previous channel in the order serves)"
	case "upstream hold", "publisher hold":
		return args[0] + " hold was removed (spec 0053 phase 4d): channel hold <tenant>/<channel> <duration>, the one delay"
	}
	if args[0] == "publisher" { // spec 0053 phase 5a-3: a tenant publishes as itself, signing with its keys
		return "publisher " + args[1] + " was removed (spec 0053 phase 5a): the tenant publishes as itself; its keys are " +
			"tenant publisher-key add|list|remove <tenant>"
	}
	flag := func(name string) bool { // a flag only: an argument that starts with "-" (a value may be "early")
		return slices.ContainsFunc(args[2:], func(f string) bool {
			if !strings.HasPrefix(f, "-") {
				return false
			}
			f = strings.TrimPrefix(strings.TrimPrefix(f, "-"), "-")
			return f == name || strings.HasPrefix(f, name+"=")
		})
	}
	switch {
	case args[0] == "release" && args[1] == "place" && flag("early"):
		return "release place -early was removed (spec 0053 phase 4d): a placement by hand never waits for the channel's delay"
	case args[0] == "upstream" && args[1] == "add" && flag("channel"):
		return "upstream add -channel was removed (spec 0053 phase 4d): add the upstream, then channel follow <tenant>/<channel> upstream:<name>"
	case args[0] == "upstream" && args[1] == "add" && flag("revocations"):
		return "upstream add -revocations was removed (spec 0053 phase 5b-1): a remote's revocations are never read or applied"
	case args[0] == "tenant" && args[1] == "publisher-key" && flag("purge-held"):
		return "tenant publisher-key remove -purge-held was removed (spec 0053 phase 5b-1): -take-back-since <RFC 3339 time> takes back " +
			"every version the key published since then"
	case (args[0] == "tenant" && args[1] == "create" || args[0] == "blob" && (args[1] == "verify" || args[1] == "gc")) && flag("domain"):
		return args[0] + " " + args[1] + " -domain was removed (spec 0053 phase 5a): one storage domain, default"
	case args[0] == "tenant" && args[1] == "limits" && (flag("bytes") || flag("upstreams") || flag("publishers")):
		return "tenant limits -bytes, -upstreams and -publishers were removed (spec 0053 phase 5a): -channels is the one limit; " +
			"the server's catalogue.max_bytes bounds each source's backlog, limits.ceilings.upstreams the upstreams any tenant " +
			"holds, and limits.ceilings.publisher_keys its publisher keys (publishers are gone: spec 0053 phase 5a-3)"
	}
	return ""
}

func (a *adminCmd) dispatch(ctx context.Context, args []string) error {
	if len(args) < 1 {
		return errUsage
	}
	if why := removedCommand(args); why != "" {
		return fmt.Errorf("%w: %s", errUsage, why)
	}
	cmd, sub := args[0], ""
	if len(args) > 1 {
		sub = args[1]
	}
	switch cmd {
	case "backup":
		if len(args) != 2 {
			return errUsage
		}
		if err := a.svc.Store.Backup(ctx, args[1]); err != nil {
			return err
		}
		a.logf("backup %q", args[1])
		return nil
	case "wellknown":
		if len(args) != 2 {
			return errUsage
		}
		t, c, err := splitPath(args[1])
		if err != nil {
			return err
		}
		doc, _, err := a.svc.Keys.WellKnown(ctx, a.actor, t, c)
		if err != nil {
			return err
		}
		fmt.Fprintln(a.out, string(doc))
		return nil
	case "bootstrap":
		return a.bootstrap(ctx, args[1:])
	case "tenant":
		switch sub {
		case "retention": // spec 0042
			return a.tenantRetention(ctx, args[2:])
		case "publisher-key": // spec 0053 phase 5a-3
			if len(args) < 3 {
				return errUsage
			}
			return a.publisherKey(ctx, args[2], args[3:])
		}
		return a.tenant(ctx, sub, args[min(2, len(args)):])
	case "version":
		return a.version(ctx, sub, args[min(2, len(args)):])
	case "channel":
		switch sub { // spec 0042
		case "retention", "retention-plan", "pin", "unpin", "retire-line":
			return a.channelRetention(ctx, sub, args[2:])
		}
		return a.channel(ctx, sub, args[min(2, len(args)):])
	case "retention":
		if sub != "run" {
			return errUsage
		}
		return a.retentionRun(ctx, args[2:])
	case "key":
		return a.key(ctx, sub, args[min(2, len(args)):])
	case "release":
		return a.release(ctx, sub, args[min(2, len(args)):])
	case "catalogue":
		return a.catalogue(ctx, sub, args[min(2, len(args)):])
	case "issuer":
		return a.issuer(ctx, sub, args[min(2, len(args)):])
	case "grant":
		return a.grant(ctx, sub, args[min(2, len(args)):])
	case "extension-group":
		return a.extensionGroup(ctx, sub, args[min(2, len(args)):])
	case "attachment":
		return a.attachment(ctx, sub, args[min(2, len(args)):])
	case "block":
		return a.block(ctx, sub, args[min(2, len(args)):])
	case "upstream":
		return a.upstream(ctx, sub, args[min(2, len(args)):])
	case "license":
		return a.license(ctx, sub, args[min(2, len(args)):])
	case "bundle":
		return a.bundle(ctx, sub, args[min(2, len(args)):])
	case "events":
		return a.events(ctx, sub, args[min(2, len(args)):])
	case "blob":
		switch {
		case sub == "check" && len(args) == 2:
			return a.blobCheck(ctx)
		case sub == "gc":
			return a.blobGC(ctx, args[2:])
		case sub == "verify":
			return a.blobVerify(ctx, args[2:])
		}
		return errUsage
	}
	return errUsage
}

// blobCheck runs the blob service's startup checks (spec 0005): the domain pinned to its store,
// marked for this deployment and not public.
func (a *adminCmd) blobCheck(ctx context.Context) error {
	svc, err := app.BlobService(ctx, a.cfg, a.svc.Store, slog.New(slog.DiscardHandler))
	if err != nil {
		return err
	}
	defer func() { _ = svc.Close() }()
	for _, d := range svc.Domains() {
		fmt.Fprintf(a.out, "domain %s ok\n", d)
	}
	return nil
}

func (a *adminCmd) table(header string, rows func(w io.Writer)) {
	w := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, header)
	rows(w)
	w.Flush()
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (a *adminCmd) tenant(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("tenant", flag.ContinueOnError)
	display := fs.String("display-name", "", "")
	confirm := fs.String("confirm", "", "")
	force := fs.Bool("force", false, "")
	states := fs.String("state", "", "")
	limits := map[string]*string{} // spec 0038
	for _, n := range store.LimitNames {
		limits[n] = fs.String(n, "", "")
	}
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	switch {
	case sub == "create" && len(pos) == 1:
		t, err := a.svc.Tenants.CreateTenant(ctx, a.actor, pos[0], *display)
		if err != nil {
			return err
		}
		a.logf("tenant create %s", t.Name)
		fmt.Fprintln(a.out, t.ID)
	case sub == "limits" && len(pos) == 1:
		return a.tenantLimits(ctx, fs, pos[0], limits)
	case sub == "list" && len(pos) == 0:
		var phases []string
		if *states != "" {
			phases = strings.Split(*states, ",")
		}
		ts_, err := a.svc.Tenants.ListTenants(ctx, a.actor, phases...)
		if err != nil {
			return err
		}
		a.table("NAME\tSTATE\tDISPLAY NAME\tCREATED", func(w io.Writer) {
			for _, t := range ts_ {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", t.Name, t.Phase(), t.DisplayName, ts(t.CreatedAt))
			}
		})
	case sub == "delete" && len(pos) == 1:
		if *confirm != pos[0] {
			return fmt.Errorf("%w: give the tenant's name again: -confirm %s", errUsage, pos[0])
		}
		t, d, err := a.svc.Tenants.Delete(ctx, a.actor, pos[0], 0, a.cfg.Tenants.MinSuspended)
		if err != nil {
			return err
		}
		a.logf("tenant delete %s", t.Name)
		fmt.Fprintf(a.out, "tenant %s is being deleted; its rows go after %s (kista serve, or kista admin tenant reap %s)\n",
			t.Name, tenants.SettlePeriod, t.Name)
		a.deletionKeys(d)
		if a.cfg.GCSettings().Interval == 0 {
			fmt.Fprintln(a.out, "gc.interval is 0: its bodies stay in storage until kista admin blob gc -apply runs")
		}
	case sub == "reap" && len(pos) == 1:
		host, _ := os.Hostname()
		r := &tenants.Reaper{Store: a.svc.Tenants.Store, Holder: fmt.Sprintf("admin/%s/%d", host, os.Getpid()),
			Log: slog.New(slog.NewTextHandler(a.errw, nil))}
		t, err := r.Reap(ctx, pos[0], *force)
		if err != nil {
			return err
		}
		if t.Phase() != store.TenantDeleted {
			return fmt.Errorf("tenant %s: the deletion pass did not finish; tenant show %s says why", t.Name, t.Name)
		}
		a.logf("tenant reap %s", t.Name)
		fmt.Fprintf(a.out, "tenant %s deleted\n", t.Name)
	case sub == "show" && len(pos) == 1:
		t, d, err := a.svc.Tenants.Show(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		line := func(k, v string) {
			if v != "" {
				fmt.Fprintf(a.out, "%-16s %s\n", k+":", v)
			}
		}
		line("name", t.Name)
		line("id", t.ID)
		line("state", t.Phase())
		line("display name", t.DisplayName)
		line("created", ts(t.CreatedAt))
		line("suspended", tsOpt(t.SuspendedAt))
		line("short prefixes", tsOpt(t.ShortPrefixAt)) // spec 0051: the host's short prefixes are its since
		line("deletable from", tsOpt(tenants.DeletableAt(t, a.cfg.Tenants.MinSuspended)))
		if d != nil {
			line("deletion by", d.StartedBy)
			line("deleting since", ts(d.StartedAt))
			line("deleted", tsOpt(d.FinishedAt))
			line("passes", strconv.FormatInt(d.Passes, 10))
			line("rows deleted", strconv.FormatInt(d.DeletedRows, 10))
			line("reached", d.Table)
			line("last error", d.LastError)
			if d.FinishedAt.IsZero() {
				line("next attempt", tsOpt(d.NextAttemptAt))
			}
			a.deletionKeys(*d)
		}
	case sub == "audience" && len(pos) >= 2:
		switch {
		case pos[0] == "add" && len(pos) == 3:
			if err := a.svc.Auth.AddAudience(ctx, a.actor, pos[1], pos[2]); err != nil {
				return err
			}
			a.logf("tenant audience add %s %s", pos[1], pos[2])
		case pos[0] == "remove" && len(pos) == 3:
			if err := a.svc.Auth.RemoveAudience(ctx, a.actor, pos[1], pos[2]); err != nil {
				return err
			}
			a.logf("tenant audience remove %s %s", pos[1], pos[2])
		case pos[0] == "list" && len(pos) == 2:
			auds, err := a.svc.Auth.ListAudiences(ctx, a.actor, pos[1])
			if err != nil {
				return err
			}
			for _, x := range auds {
				fmt.Fprintln(a.out, x)
			}
		default:
			return errUsage
		}
	case (sub == "suspend" || sub == "resume") && len(pos) == 1:
		state := map[string]string{"suspend": store.TenantSuspended, "resume": store.TenantActive}[sub]
		if _, err := a.svc.Tenants.SetTenantState(ctx, a.actor, pos[0], state, 0); err != nil {
			return err
		}
		a.logf("tenant %s %s", sub, pos[0])
	default:
		return errUsage
	}
	return nil
}

func (a *adminCmd) version(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	kind := fs.String("kind", "", "")
	var capis multi
	fs.Var(&capis, "c-api", "")
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	switch {
	case sub == "add" && len(pos) == 1:
		v, err := a.svc.Tenants.AddVersion(ctx, a.actor, pos[0], *kind, capis)
		if err != nil {
			return err
		}
		a.logf("version add %s", v.Name)
	case sub == "c-api" && len(pos) == 1 && len(capis) == 1:
		v, err := a.svc.Tenants.AddVersionCAPI(ctx, a.actor, pos[0], capis[0])
		if err != nil {
			return err
		}
		a.logf("version c-api %s %s", v.Name, capis[0])
	case sub == "list" && len(pos) == 0:
		vs, err := a.svc.Tenants.ListVersions(ctx)
		if err != nil {
			return err
		}
		a.table("NAME\tKIND\tC API", func(w io.Writer) {
			for _, v := range vs {
				var cs []string
				for _, c := range v.CAPIs {
					cs = append(cs, c.String())
				}
				fmt.Fprintf(w, "%s\t%s\t%s\n", v.Name, v.Kind, strings.Join(cs, " "))
			}
		})
	default:
		return errUsage
	}
	return nil
}

func (a *adminCmd) channel(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("channel", flag.ContinueOnError)
	kind := fs.String("kind", "", "")
	ptype := fs.String("type", "", "") // spec 0034: the package type a new channel serves
	var add, remove multi
	fs.Var(&add, "add", "")
	fs.Var(&remove, "remove", "")
	set := fs.String("set", "", "")
	mode := fs.String("mode", "", "")
	clear := fs.Bool("clear", false, "")
	up := new(string)
	if sub == "create" { // spec 0053 phase 4c: the duckdb-core upstream a passthrough channel follows
		fs.StringVar(up, "upstream", "", "")
	}
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	changes := *set != "" || *mode != ""
	switch {
	case sub == "source" && (len(pos) == 1 || len(pos) == 2) && (!changes || !*clear) && (len(pos) == 2 || !changes && !*clear):
		return a.channelSource(ctx, pos, *set, *mode, *clear)
	// spec 0053 phase 4c: a follow's mode, given with its source
	case sub == "follow" && (len(pos) == 2 || len(pos) == 1 && *mode == ""), sub == "unfollow" && len(pos) == 2 && *mode == "":
		return a.channelFollow(ctx, sub, pos, *mode)
	case sub == "order" && (len(pos) == 1 || len(pos) >= 3 && !*clear):
		return a.channelOrder(ctx, pos[0], *ptype, pos[1:], *clear)
	case sub == "hold" && (len(pos) == 1 || len(pos) == 2):
		t, c, err := splitPath(pos[0])
		if err != nil {
			return err
		}
		if len(pos) == 1 {
			d, err := a.svc.Releases.ChannelHold(ctx, a.actor, t, c)
			if err != nil {
				return err
			}
			fmt.Fprintln(a.out, d)
			return nil
		}
		d, err := parseHold(pos[1])
		if err != nil {
			return err
		}
		if _, err := a.svc.Releases.SetChannelHold(ctx, a.actor, t, c, d); err != nil {
			return err
		}
		a.logf("channel hold %s/%s %s", t, c, d)
	case sub == "create" && len(pos) == 1 && (*up == "" || *kind == store.ChannelPassthrough && (*ptype == "" || *ptype == pkgtype.DuckDBExtension)):
		t, c, err := splitPath(pos[0])
		if err != nil {
			return err
		}
		var ch store.Channel
		if *up != "" {
			ch, err = a.svc.Tenants.CreatePassthrough(ctx, a.actor, t, c, *up)
		} else {
			ch, err = a.svc.Tenants.CreateChannel(ctx, a.actor, t, c, *kind, *ptype)
		}
		if err != nil {
			return err
		}
		if *up != "" {
			a.logf("channel create %s/%s (%s, following upstream:%s)", t, ch.Name, typedKind(ch), *up)
		} else {
			a.logf("channel create %s/%s (%s)", t, ch.Name, typedKind(ch))
		}
	case sub == "versions" && len(pos) == 1:
		t, c, err := splitPath(pos[0])
		if err != nil {
			return err
		}
		vs, err := a.svc.Tenants.SetChannelVersions(ctx, a.actor, t, c, add, remove)
		if err != nil {
			return err
		}
		if len(add)+len(remove) > 0 {
			a.logf("channel versions %s/%s +%v -%v", t, c, []string(add), []string(remove))
		}
		fmt.Fprintln(a.out, strings.Join(vs, "\n"))
	case sub == "list" && len(pos) == 1:
		cs, err := a.svc.Tenants.ListChannels(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		a.table("NAME\tKIND\tVERSION\tCREATED", func(w io.Writer) {
			for _, c := range cs {
				fmt.Fprintf(w, "%s\t%s\t%d\t%s\n", c.Name, typedKind(c), c.Version, ts(c.CreatedAt))
			}
		})
	default:
		return errUsage
	}
	return nil
}

// parseHold reads a hold: a duration (36h, 90m) or whole days (2d); 0 for none (spec 0033).
func parseHold(s string) (time.Duration, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		days, err := strconv.Atoi(n)
		if err != nil || days < 0 || days > 3650 { // beyond any hold; and no overflow
			return 0, fmt.Errorf("%w: a hold is a duration such as 24h or 2d, 0 for none", errUsage)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	if s == "0" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%w: a hold is a duration such as 24h or 2d, 0 for none", errUsage)
	}
	return d, nil
}

// typedKind is a channel's kind, with its package type when it is not the default (spec 0034).
func typedKind(c store.Channel) string {
	if c.PackageType != pkgtype.Default {
		return c.Kind + "/" + c.PackageType
	}
	return c.Kind
}

// channelSource lists a channel's sources, shows one name's, or sets or clears it (spec 0031), and
// its rule's mode (spec 0033).
func (a *adminCmd) channelSource(ctx context.Context, pos []string, set, mode string, clear bool) error {
	t, c, err := splitPath(pos[0])
	if err != nil {
		return err
	}
	var vs []release.SourceView
	switch {
	case len(pos) == 1:
		if vs, err = a.svc.Releases.Sources(ctx, a.actor, t, c); err != nil {
			return err
		}
	case clear:
		if err := a.svc.Releases.ClearSource(ctx, a.actor, t, c, pos[1]); err != nil {
			return err
		}
		a.logf("channel source %s/%s %s cleared", t, c, pos[1])
		return nil
	case set != "" || mode != "":
		if set == "" { // the mode alone: the rule's source stays
			cur, err := a.svc.Releases.Source(ctx, a.actor, t, c, pos[1])
			if err != nil {
				return err
			}
			if set = cur.Source; set == "" {
				return fmt.Errorf("%s has no source in the channel: -set one", pos[1])
			}
		}
		v, err := a.svc.Releases.SetSource(ctx, a.actor, t, c, pos[1], set, mode)
		if err != nil {
			return err
		}
		a.logf("channel source %s/%s %s %s %s", t, c, pos[1], set, v.Mode)
		vs = []release.SourceView{v}
	default:
		v, err := a.svc.Releases.Source(ctx, a.actor, t, c, pos[1])
		if err != nil {
			return err
		}
		vs = []release.SourceView{v}
	}
	a.table("NAME\tSOURCE\tMODE\tCURRENT\tNEWEST\tSET BY\tSET AT\tRELEASES BY SOURCE\tLAST OUTCOME\tSERVING", func(w io.Writer) {
		for _, v := range vs {
			src, by, at := v.Source, v.SetBy, ts(v.SetAt)
			if src == "" {
				src, by, at = "-", "-", "-"
			}
			var avail []string
			for s, n := range v.Available {
				avail = append(avail, fmt.Sprintf("%s=%d", s, n))
			}
			slices.Sort(avail)
			// SERVING: the removed source the rule replaced, served until the rule's source has a current release
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.Name, src, dash(v.Mode), dash(v.Current), dash(v.Newest), by, at,
				strings.Join(avail, " "), dash(v.Outcome), dash(v.Serving))
		}
	})
	return nil
}

func (a *adminCmd) key(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("key", flag.ContinueOnError)
	ref := fs.String("signer", "", "")
	active := fs.Bool("active", false, "")
	force := fs.Bool("force", false, "")
	pos, err := flags(fs, args)
	if err != nil {
		return errUsage
	}
	if sub == "check" {
		if len(pos) != 0 || *ref == "" {
			return errUsage
		}
		sg, err := a.svc.Sources.Open(ctx, *ref)
		if err != nil {
			return err
		}
		if err := keys.Probe(ctx, sg); err != nil {
			return err
		}
		fmt.Fprintln(a.out, sg.ID(), extfile.Fingerprint(sg.Public()), "protection="+a.svc.Sources.Protection(sg.ID()))
		return nil
	}
	if len(pos) < 1 {
		return errUsage
	}
	t, c, err := splitPath(pos[0])
	if err != nil {
		return err
	}
	switch {
	case sub == "add" && len(pos) == 1 && *ref != "":
		k, err := a.svc.Keys.Add(ctx, a.actor, t, c, *ref, *active)
		if err != nil {
			return err
		}
		a.logf("key add %s/%s %s (%s)", t, c, k.Fingerprint, k.State)
		fmt.Fprintln(a.out, k.ID, k.Fingerprint)
	case sub == "list" && len(pos) == 1:
		ks, err := a.svc.Keys.List(ctx, a.actor, t, c)
		if err != nil {
			return err
		}
		a.table("ID\tFINGERPRINT\tSTATE\tSIGNER\tPROTECTION\tTRUSTED SINCE\tSTATE CHANGED", func(w io.Writer) {
			for _, k := range ks {
				p := a.svc.Sources.Protection(k.SignerRef)
				if p == "" {
					p = "-" // a source no longer configured
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", k.ID, k.Fingerprint, k.State, k.SignerRef, p, ts(k.TrustedSince), ts(k.StateChangedAt))
			}
		})
	case (sub == "activate" || sub == "retire") && len(pos) == 2:
		do := a.svc.Keys.Activate
		if sub == "retire" {
			do = a.svc.Keys.Retire
		}
		k, err := do(ctx, a.actor, t, c, pos[1], 0, *force)
		if errors.Is(err, keys.ErrTooSoon) {
			return fmt.Errorf("%w (wait, or use -force)", err)
		}
		if err != nil {
			return err
		}
		forced := ""
		if *force {
			forced = " (forced)"
		}
		a.logf("key %s %s/%s %s%s", sub, t, c, k.Fingerprint, forced)
		if sub == "activate" {
			fmt.Fprintf(a.errw, "the key signs new releases now; existing ones are served with the old key's signatures "+
				"until a re-sign (kista serve with serve.resign, or kista admin key resign %s/%s) moves the serving key\n", t, c)
		}
	case sub == "resign" && len(pos) == 1:
		if err := a.svc.Tenants.Authz.Allow(ctx, a.actor, authz.VerbAdmin, authz.Resource{Tenant: t, Channel: c}); err != nil {
			return err
		}
		ch, err := a.svc.Store.GetChannel(ctx, t, c)
		if err != nil {
			return err
		}
		signed, moved, err := a.svc.Releases.Resign(ctx, ch.ID, nil)
		if err != nil {
			return err
		}
		a.logf("key resign %s/%s: %d signatures, serving key moved: %v", t, c, signed, moved)
	case sub == "events" && len(pos) == 1:
		evs, err := a.svc.Keys.Events(ctx, a.actor, t, c)
		if err != nil {
			return err
		}
		a.table("AT\tKEY\tFROM\tTO\tACTOR\tFORCED", func(w io.Writer) {
			for _, e := range evs {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%v\n", ts(e.At), e.KeyID, e.From, e.To, e.Actor, e.Forced)
			}
		})
	default:
		return errUsage
	}
	return nil
}

func (a *adminCmd) release(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("release", flag.ContinueOnError)
	name := fs.String("name", "", "")
	private := fs.Bool("private", false, "")
	notCurrent := fs.Bool("not-current", false, "")
	source := fs.String("source", "", "")
	version := fs.String("version", "", "")
	force := fs.Bool("force", false, "")
	ptype := fs.String("type", "", "") // spec 0034: a placement's builds' package type ("": the channel's)
	pos, err := flags(fs, args)
	if err != nil || len(pos) == 0 || *ptype != "" && sub != "place" {
		return errUsage
	}
	if *ptype != "" {
		if _, err := pkgtype.Parse(*ptype); err != nil {
			return err
		}
	}
	t, c, err := splitPath(pos[0])
	if err != nil {
		return err
	}
	switch {
	case sub == "list" && len(pos) == 1:
		rs, err := a.svc.Releases.List(ctx, a.actor, t, c, *name)
		if err != nil {
			return err
		}
		a.table("ID\tNAME\tVERSION\tPLATFORM\tSLOT\tSTATE\tVISIBILITY\tSEQ\tCREATED", func(w io.Writer) {
			for _, r := range rs {
				seq := "-"
				if r.Seq > 0 {
					seq = strconv.FormatInt(r.Seq, 10)
				}
				state := r.State
				if r.Withdrawn { // spec 0033 phase B: served nowhere
					state += " (withdrawn)"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Name, r.PackageVersion, r.Platform, r.Slot,
					state, r.Visibility, seq, ts(r.CreatedAt))
			}
		})
	case sub == "place" && len(pos) == 1 && *name != "" && *source != "" && *version != "":
		rs, existed, err := a.svc.Releases.Place(ctx, a.actor, t, c, *name, release.PlaceOptions{Source: *source, Version: *version,
			PackageType: *ptype, Private: *private, NotCurrent: *notCurrent})
		if err != nil {
			return err
		}
		if existed {
			fmt.Fprintln(a.errw, "the releases already exist")
		}
		for _, r := range rs {
			a.logf("release place %s %s/%s %s %s %s %s", *source, t, c, r.Name, r.PackageVersion, r.Platform, r.Slot)
			fmt.Fprintln(a.out, r.ID)
		}
	case len(pos) == 2 && slices.Contains([]string{"yank", "deprecate", "activate", "current", "public", "private", "restore"}, sub):
		r, err := a.svc.Releases.Apply(ctx, a.actor, t, c, "", pos[1], release.Change(sub), 0)
		if err != nil {
			return err
		}
		a.logf("release %s %s/%s %s (%s %s, %s)", sub, t, c, r.ID, r.Name, r.PackageVersion, r.State)
	case len(pos) == 2 && sub == "purge":
		if *force { // the operator vouches that every replica runs this version
			a.svc.Releases.PurgeOff = false
		}
		r, err := a.svc.Releases.Purge(ctx, a.actor, t, c, "", pos[1], 0)
		if err != nil {
			return err
		}
		a.logf("release purge %s/%s %s (%s %s %s %s)", t, c, r.ID, r.Name, r.PackageVersion, r.Platform, r.Slot)
	default:
		return errUsage
	}
	return nil
}

// claimPath parses a claim path: a JSON array of keys (for keys with dots), or keys joined by dots.
func claimPath(s string) ([]string, error) {
	p, err := auth.ParseClaimPath(s)
	if err != nil {
		return nil, fmt.Errorf("%w: claim path %q", errUsage, s)
	}
	return p, nil
}

func (a *adminCmd) issuer(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("issuer", flag.ContinueOnError)
	name := fs.String("name", "", "")
	issURL := fs.String("url", "", "")
	jwks := fs.String("jwks-uri", "", "")
	var algs, require multi
	fs.Var(&algs, "alg", "")
	fs.Var(&require, "require", "")
	roles := fs.String("roles-claim", "", "")
	groups := fs.String("groups-claim", "", "")
	client := fs.String("client-claim", "", "")
	life := fs.Duration("max-lifetime", 0, "")
	clientID := fs.String("client-id", "", "")
	scopes := fs.String("scopes", "", "")
	audience := fs.String("audience", "", "")
	audParam := fs.String("audience-parameter", "", "")
	remove := fs.Bool("remove", false, "")
	pos, err := flags(fs, args)
	if err != nil || len(pos) == 0 {
		return errUsage
	}
	switch {
	case sub == "add" && len(pos) == 1 && *name != "" && *issURL != "":
		is := store.Issuer{Name: *name, URL: *issURL, JWKSURI: *jwks, Algorithms: algs, MaxTokenLifetime: *life,
			RequiredClaims: map[string]string{}}
		for _, r := range require {
			k, v, ok := strings.Cut(r, "=")
			if !ok {
				return fmt.Errorf("%w: -require claim=value", errUsage)
			}
			is.RequiredClaims[k] = v
		}
		if is.RolesClaim, err = claimPath(*roles); err != nil {
			return err
		}
		if is.GroupsClaim, err = claimPath(*groups); err != nil {
			return err
		}
		if is.ClientClaim, err = claimPath(*client); err != nil {
			return err
		}
		out, err := a.svc.Auth.AddIssuer(ctx, a.actor, pos[0], is)
		if err != nil {
			return err
		}
		a.logf("issuer add %s %s %s", pos[0], out.Name, out.URL)
	case sub == "list" && len(pos) == 1:
		iss, err := a.svc.Auth.ListIssuers(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		a.table("NAME\tURL\tJWKS\tALGORITHMS\tREQUIRED CLAIMS\tROLES\tGROUPS\tCLIENT\tMAX LIFETIME", func(w io.Writer) {
			for _, is := range iss {
				var req []string
				for k, v := range is.RequiredClaims {
					req = append(req, k+"="+v)
				}
				sort.Strings(req)
				jwks := is.JWKSURI
				if jwks == "" {
					jwks = "(discovered)"
				}
				path := func(p []string) string { b, _ := json.Marshal(p); return string(b) }
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", is.Name, is.URL, jwks, strings.Join(is.Algorithms, " "),
					strings.Join(req, ","), path(is.RolesClaim), path(is.GroupsClaim), path(is.ClientClaim), is.MaxTokenLifetime)
			}
		})
	case sub == "remove" && len(pos) == 2:
		if err := a.svc.Auth.RemoveIssuer(ctx, a.actor, pos[0], pos[1], ""); err != nil {
			return err
		}
		a.logf("issuer remove %s %s", pos[0], pos[1])
	case sub == "console" && len(pos) == 2 && *remove && *clientID == "" && *scopes == "" && *audience == "" && *audParam == "":
		if err := a.svc.Auth.RemoveConsoleClient(ctx, a.actor, pos[0], pos[1], ""); err != nil {
			return err
		}
		a.logf("issuer console %s %s removed", pos[0], pos[1])
	case sub == "console" && len(pos) == 2 && *clientID != "" && !*remove:
		sc := strings.FieldsFunc(*scopes, func(r rune) bool { return r == ',' || r == ' ' })
		if len(sc) == 0 {
			sc = config.DefaultConsoleScopes
		}
		c, err := a.svc.Auth.SetConsoleClient(ctx, a.actor, pos[0], pos[1], "", store.ConsoleClient{ClientID: *clientID,
			Scopes: sc, Audience: *audience, AudienceParameter: *audParam})
		if err != nil {
			return err
		}
		a.logf("issuer console %s %s %s", pos[0], pos[1], c.ClientID)
	default:
		return errUsage
	}
	return nil
}

func (a *adminCmd) grant(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("grant", flag.ContinueOnError)
	principal := fs.String("principal", "", "")
	var verbs multi
	fs.Var(&verbs, "verb", "")
	channel := fs.String("channel", "", "")
	extension := fs.String("extension", "", "")
	group := fs.String("extension-group", "", "")
	// spec 0034: a grant's package type ("": the default for its shape; "*" any type, without a name)
	ptype := fs.String("type", "", "")
	pos, err := flags(fs, args)
	if err != nil || len(pos) == 0 {
		return errUsage
	}
	switch {
	case sub == "add" && len(pos) == 1 && *principal != "" && len(verbs) > 0:
		g, err := a.svc.Auth.AddGrant(ctx, a.actor, pos[0], *principal, verbs,
			tenants.GrantOn{Channel: *channel, Package: *extension, PackageGroup: *group, PackageType: *ptype})
		if err != nil {
			return err
		}
		a.logf("grant add %s %s %s", pos[0], g.Principal(), strings.Join(g.Verbs, ","))
		fmt.Fprintln(a.out, g.ID)
	case sub == "list" && len(pos) == 1:
		if *group != "" {
			if err := store.ValidGroupName(*group); err != nil {
				return err
			}
		}
		if *extension != "" {
			if err := release.ValidName(*extension); err != nil {
				return err
			}
		}
		typ, err := pkgtype.Parse(*ptype)
		if err != nil {
			return err
		}
		gs, err := a.svc.Auth.ListGrants(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		a.grantTable(gs, *group, typ, *extension)
	case sub == "remove" && len(pos) == 2:
		if err := a.svc.Auth.RemoveGrant(ctx, a.actor, pos[0], pos[1]); err != nil {
			return err
		}
		a.logf("grant remove %s %s", pos[0], pos[1])
	default:
		return errUsage
	}
	return nil
}

// grantTable prints grants; with group, those on it; with extension, those reaching it (of
// packageType: spec 0034) (spec 0017). A grant's package type shows before its extension when it is
// not the default for its shape (type:name, type:*).
func (a *adminCmd) grantTable(gs []store.Grant, group, packageType, extension string) {
	a.table("ID\tPRINCIPAL\tVERBS\tCHANNEL\tEXTENSION", func(w io.Writer) {
		for _, g := range gs {
			if group != "" && g.PackageGroupName != group {
				continue
			}
			if extension != "" && !reaches(g, packageType, extension) {
				continue
			}
			ch, ext := g.ChannelName, g.Package
			if ch == "" {
				ch = "*"
			}
			switch {
			case g.PackageGroupName != "":
				ext = "extension-group:" + g.PackageGroupName
			case ext == "":
				ext = "*"
			}
			if t := g.TypeShown(); t != "" {
				ext = t + ":" + ext
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", g.ID, g.Principal(), strings.Join(g.Verbs, ","), ch, ext)
		}
	})
}

// reaches reports whether a grant gives some verb on a package, in its own channel scope.
func reaches(g store.Grant, packageType, extension string) bool {
	_, verbs := authz.Reaching(g, "", packageType, extension)
	return len(verbs) > 0
}

// attachment manages documents about the bodies of a tenant's own source's builds (spec 0011; spec
// 0053 phase 5b-2): the CLI acts as the OS, so what it writes is the server's (any kind, a report
// too), and it changes any document; it lists what the tenant sees. The server's documents about
// another source's entry are the API's until 5c.
func (a *adminCmd) attachment(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("attachment", flag.ContinueOnError)
	bodyHash := fs.String("body-hash", "", "")
	kind := fs.String("kind", "", "")
	mediaType := fs.String("media-type", "", "")
	title := fs.String("title", "", "")
	supersedes := fs.String("supersedes", "", "")
	content := fs.Bool("content", false, "")
	ptype := fs.String("type", "", "") // spec 0034: the name's package type
	pos, err := flags(fs, args)
	if err != nil || len(pos) < 2 {
		return errUsage
	}
	typ, err := pkgtype.Parse(*ptype)
	if err != nil {
		return err
	}
	t, ext := pos[0], pos[1]
	sc, pkg := attachment.Scope{Tenant: t}, pkgtype.Key{Type: typ, Name: ext}
	withBlob := func() (func(), error) {
		svc, err := app.BlobService(ctx, a.cfg, a.svc.Store, slog.New(slog.NewTextHandler(a.errw, &slog.HandlerOptions{Level: slog.LevelWarn})))
		if err != nil {
			return nil, err
		}
		a.svc.WithBlob(svc)
		return func() { _ = svc.Close() }, nil
	}
	switch {
	case sub == "add" && len(pos) == 3 && *bodyHash != "" && *kind != "" && *mediaType != "" && *title != "":
		var b []byte
		if pos[2] == "-" {
			b, err = io.ReadAll(io.LimitReader(a.in, attachment.MaxConfigurableSize+1))
		} else {
			b, err = os.ReadFile(pos[2])
		}
		if err != nil {
			return err
		}
		done, err := withBlob()
		if err != nil {
			return err
		}
		defer done()
		x, err := a.svc.Attachments.Attach(ctx, a.actor, sc, pkg, attachment.AttachInput{BodyHash: *bodyHash, Kind: *kind,
			MediaType: *mediaType, Title: *title, Supersedes: *supersedes, Content: b})
		if err != nil {
			return err
		}
		a.logf("attachment add %s %s %s %s", t, ext, x.Kind, x.ID)
		fmt.Fprintln(a.out, x.ID)
	case sub == "list" && len(pos) == 2:
		all, err := a.svc.Attachments.List(ctx, a.actor, sc, pkg, "")
		if err != nil {
			return err
		}
		labels, err := a.svc.Attachments.Labels(ctx, sc, all)
		if err != nil {
			return err
		}
		heads := map[string]bool{}
		for _, x := range attachment.Heads(all) {
			heads[x.ID] = true
		}
		a.table("ID\tSOURCE\tBODY\tKIND\tTITLE\tWRITTEN BY\tVISIBILITY\tHEAD\tSUMMARY", func(w io.Writer) {
			for _, x := range all {
				if *bodyHash != "" && x.BodyHash != *bodyHash {
					continue
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%v\t%s\n", x.ID, store.Label(labels, x.Source), x.BodyHash[:12], x.Kind, x.Title,
					x.WrittenBy, x.Visibility, heads[x.ID], x.Summary)
			}
		})
	case sub == "show" && len(pos) == 3:
		if *content {
			done, err := withBlob()
			if err != nil {
				return err
			}
			defer done()
			return a.svc.Attachments.Content(ctx, a.actor, sc, pkg, pos[2], func(_ store.Attachment, b []byte) error {
				_, err := a.out.Write(b)
				return err
			})
		}
		x, err := a.svc.Attachments.Get(ctx, a.actor, sc, pkg, pos[2])
		if err != nil {
			return err
		}
		labels, err := a.svc.Attachments.Labels(ctx, sc, []store.Attachment{x})
		if err != nil {
			return err
		}
		fmt.Fprintf(a.out, "%s %s %q\nsource %s, body %s\nmedia type %s, %d bytes, sha256 %s\nwritten by the %s (%s), %s\nsummary %s\n",
			x.ID, x.Kind, x.Title, store.Label(labels, x.Source), x.BodyHash, x.MediaType, x.Size, x.ContentHash, x.WrittenBy, x.AttachedBy,
			x.Visibility, x.Summary)
	case (sub == "readers" || sub == "administrators") && len(pos) == 3:
		if _, err := a.svc.Attachments.SetVisibility(ctx, a.actor, sc, pkg, pos[2], sub, 0); err != nil {
			return err
		}
		a.logf("attachment %s %s %s %s", sub, t, ext, pos[2])
	case sub == "remove" && len(pos) == 3:
		done, err := withBlob()
		if err != nil {
			return err
		}
		defer done()
		if err := a.svc.Attachments.Remove(ctx, a.actor, sc, pkg, pos[2]); err != nil {
			return err
		}
		a.logf("attachment remove %s %s %s", t, ext, pos[2])
	default:
		return errUsage
	}
	return nil
}

func (a *adminCmd) extensionGroup(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("extension-group", flag.ContinueOnError)
	description := fs.String("description", "", "")
	add := fs.String("add", "", "")
	remove := fs.String("remove", "", "")
	ptype := fs.String("type", "", "") // spec 0034: the members' package type
	pos, err := flags(fs, args)
	if err != nil || len(pos) == 0 {
		return errUsage
	}
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' })
	}
	switch {
	case sub == "add" && len(pos) == 2:
		if _, err := a.svc.Auth.CreatePackageGroup(ctx, a.actor, pos[0], pos[1], *description); err != nil {
			return err
		}
		a.logf("extension-group add %s %s", pos[0], pos[1])
	case sub == "list" && len(pos) == 1:
		gs, _, err := a.svc.Auth.ListPackageGroups(ctx, a.actor, pos[0], "", "")
		if err != nil {
			return err
		}
		a.table("NAME\tMEMBERS\tGRANTS\tDESCRIPTION", func(w io.Writer) {
			for _, g := range gs {
				fmt.Fprintf(w, "%s\t%d\t%d\t%s\n", g.Name, g.Members, g.Grants, g.Description)
			}
		})
	case sub == "show" && len(pos) == 2:
		g, _, err := a.svc.Auth.GetPackageGroup(ctx, a.actor, pos[0], pos[1])
		if err != nil {
			return err
		}
		ms, err := a.svc.Auth.PackageGroupMembers(ctx, a.actor, pos[0], pos[1])
		if err != nil {
			return err
		}
		gs, err := a.svc.Auth.ListGrants(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(a.out, "%s: %s\ncreated %s by %s\n\nmembers (%d):\n", g.Name, g.Description, ts(g.CreatedAt), g.CreatedBy, len(ms))
		for _, m := range ms {
			fmt.Fprintf(a.out, "  %s\n", memberName(m))
		}
		fmt.Fprintln(a.out, "\ngrants:")
		a.grantTable(gs, g.Name, "", "")
	case sub == "description" && len(pos) == 3:
		if _, err := a.svc.Auth.SetPackageGroupDescription(ctx, a.actor, pos[0], pos[1], pos[2], 0); err != nil {
			return err
		}
		a.logf("extension-group description %s %s", pos[0], pos[1])
	case sub == "remove" && len(pos) == 2:
		if err := a.svc.Auth.RemovePackageGroup(ctx, a.actor, pos[0], pos[1], 0); err != nil {
			return err
		}
		a.logf("extension-group remove %s %s", pos[0], pos[1])
	case sub == "members" && len(pos) == 2 && *add == "" && *remove == "":
		ms, err := a.svc.Auth.PackageGroupMembers(ctx, a.actor, pos[0], pos[1])
		if err != nil {
			return err
		}
		a.table("NAME\tADDED\tBY", func(w io.Writer) {
			for _, m := range ms {
				fmt.Fprintf(w, "%s\t%s\t%s\n", memberName(m), ts(m.AddedAt), m.AddedBy)
			}
		})
	case sub == "members" && len(pos) == 2:
		// every name checked first, then in batches of tenants.MaxMemberChange: removals first, so a
		// full group can take others
		for _, n := range slices.Concat(split(*add), split(*remove)) {
			if err := release.ValidName(n); err != nil {
				return err
			}
		}
		var ops [][2][]string
		for _, part := range []struct {
			names  []string
			remove bool
		}{{split(*remove), true}, {split(*add), false}} {
			for i := 0; i < len(part.names); i += tenants.MaxMemberChange {
				batch := part.names[i:min(i+tenants.MaxMemberChange, len(part.names))]
				if part.remove {
					ops = append(ops, [2][]string{nil, batch})
				} else {
					ops = append(ops, [2][]string{batch, nil})
				}
			}
		}
		var added, removed int
		for _, op := range ops {
			ad, rm, err := a.svc.Auth.ChangePackageGroupMembers(ctx, a.actor, pos[0], pos[1], *ptype, op[0], op[1])
			if err != nil {
				if added+removed > 0 {
					a.logf("extension-group members %s %s: %d added, %d removed before the error", pos[0], pos[1], added, removed)
				}
				return err
			}
			added, removed = added+len(ad), removed+len(rm)
		}
		a.logf("extension-group members %s %s: %d added, %d removed", pos[0], pos[1], added, removed)
	default:
		return errUsage
	}
	return nil
}

// memberName is a group member's name, with its package type when it is not the default (spec
// 0034: type:name).
func memberName(m store.GroupMember) string {
	if m.PackageType != pkgtype.Default {
		return m.PackageType + ":" + m.Name
	}
	return m.Name
}

func (a *adminCmd) block(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("block", flag.ContinueOnError)
	reason := fs.String("reason", "", "")
	pos, err := flags(fs, args)
	if err != nil || len(pos) == 0 {
		return errUsage
	}
	switch {
	case sub == "add" && len(pos) == 2 && *reason != "":
		b, existed, err := a.svc.Releases.Block(ctx, a.actor, pos[0], pos[1], *reason)
		if err != nil {
			return err
		}
		if existed {
			fmt.Fprintln(a.errw, "the body was blocked already; its releases are yanked")
		}
		a.logf("block add %s %s", pos[0], b.BodyHash)
	case sub == "list" && len(pos) == 1:
		bs, err := a.svc.Releases.ListBlocks(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		builds, err := a.svc.Releases.BlockBuilds(ctx, a.actor, pos[0], "")
		if err != nil {
			return err
		}
		// spec 0041: what the body is, the first of the tenant's builds of it and how many more
		a.table("BODY HASH\tREASON\tCREATED\tBY\tWHAT", func(w io.Writer) {
			for _, b := range bs {
				what := "-"
				if bb := builds[b.BodyHash]; len(bb) > 0 {
					what = fmt.Sprintf("%s %s %s %s", bb[0].Source, bb[0].Name, bb[0].Version, bb[0].Platform)
					if len(bb) > 1 {
						what += fmt.Sprintf(" +%d", len(bb)-1)
					}
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", b.BodyHash, b.Reason, ts(b.CreatedAt), b.CreatedBy, what)
			}
		})
	case sub == "remove" && len(pos) == 2:
		if err := a.svc.Releases.Unblock(ctx, a.actor, pos[0], pos[1]); err != nil {
			return err
		}
		a.logf("block remove %s %s", pos[0], pos[1])
	default:
		return errUsage
	}
	return nil
}

func (a *adminCmd) publisherKey(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("tenant publisher-key", flag.ContinueOnError)
	expires := fs.String("expires", "", "")
	takeBackSince := fs.String("take-back-since", "", "") // spec 0053 phase 5b-1: a stolen key's versions
	pos, err := flags(fs, args)
	if err != nil || *takeBackSince != "" && sub != "remove" {
		return errUsage
	}
	switch {
	case sub == "add" && len(pos) == 2:
		var at time.Time
		if *expires != "" {
			if d, ok := strings.CutSuffix(*expires, "d"); ok {
				n, err := strconv.Atoi(d)
				if err != nil || n <= 0 || n > 366 {
					return fmt.Errorf("%w: -expires <days>d or an RFC 3339 time", errUsage)
				}
				at = time.Now().Add(time.Duration(n) * 24 * time.Hour)
			} else if at, err = time.Parse(time.RFC3339, *expires); err != nil {
				return fmt.Errorf("%w: -expires <days>d or an RFC 3339 time", errUsage)
			}
		}
		in := a.in
		if pos[1] != "-" {
			f, err := os.Open(pos[1])
			if err != nil {
				return err
			}
			defer f.Close()
			in = f
		}
		line, err := io.ReadAll(io.LimitReader(in, 4096))
		if err != nil {
			return err
		}
		k, err := a.svc.Auth.AddPublisherKey(ctx, a.actor, pos[0], string(line), at)
		if err != nil {
			return err
		}
		a.logf("tenant publisher-key add %s %s %s", pos[0], k.ID, k.Fingerprint)
		fmt.Fprintln(a.out, k.ID)
	case *expires != "":
		return errUsage // -expires is add's
	case sub == "list" && len(pos) == 1:
		ks, err := a.svc.Auth.ListPublisherKeys(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		a.table("ID\tFINGERPRINT\tTYPE\tTITLE\tEXPIRES\tLAST USED\tCREATED\tBY", func(w io.Writer) {
			for _, k := range ks {
				exp, used := "-", "-"
				if !k.ExpiresAt.IsZero() {
					exp = ts(k.ExpiresAt)
				}
				if !k.LastUsedAt.IsZero() {
					used = ts(k.LastUsedAt)
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", k.ID, k.Fingerprint, k.Type, k.Title, exp, used, ts(k.CreatedAt), k.CreatedBy)
			}
		})
	case sub == "remove" && len(pos) == 2:
		var since time.Time
		if *takeBackSince != "" {
			if since, err = time.Parse(time.RFC3339, *takeBackSince); err != nil || since.IsZero() {
				return fmt.Errorf("%w: -take-back-since <RFC 3339 time>", errUsage)
			}
		}
		taken, err := a.svc.Auth.RemovePublisherKey(ctx, a.actor, pos[0], pos[1], since)
		if err != nil {
			return err
		}
		if since.IsZero() {
			a.logf("tenant publisher-key remove %s %s", pos[0], pos[1])
			break
		}
		a.logf("tenant publisher-key remove %s %s: %d versions published since %s taken back", pos[0], pos[1], len(taken),
			since.UTC().Format(time.RFC3339))
		a.table("TYPE\tNAME\tVERSION", func(w io.Writer) { // spec 0053 phase 5b-1: what the removal took back
			for _, tb := range taken {
				fmt.Fprintf(w, "%s\t%s\t%s\n", tb.PackageType, tb.Name, tb.Version)
			}
		})
	default:
		return errUsage
	}
	return nil
}

func commaList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

func (a *adminCmd) upstream(ctx context.Context, sub string, args []string) error {
	if sub == "extension" || sub == "platform" || sub == "key" {
		if len(args) == 0 {
			return errUsage
		}
		return a.upstreamItem(ctx, sub, args[0], args[1:])
	}
	fs := flag.NewFlagSet("upstream", flag.ContinueOnError)
	kind := fs.String("kind", "", "")
	platforms := fs.String("platforms", "", "")
	extensions := fs.String("extensions", "", "")
	prefix := fs.String("prefix", "", "")
	keys := fs.String("keys", "", "")
	public := fs.Bool("public", false, "")
	dryRun := fs.Bool("dry-run", false, "")
	outcome := fs.String("outcome", "", "")
	mode := fs.String("mode", "", "")
	cred := fs.String("credential", "", "")
	fetch := fs.String("fetch", "", "")
	sync := fs.Bool("sync", false, "")
	duckdbVersions := fs.String("duckdb-versions", "", "")
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	show := func(u store.Upstream) {
		// spec 0053 phase 5b-1: its id, which names its source once it is removed (upstream-id:<id>; phase 5b-5)
		fmt.Fprintf(a.out, "name: %s\nid: %s\nkind: %s\nmode: %s\nstate: %s\nvisibility: %s\nplatforms: %s\n", u.Name, u.ID, u.Kind, u.Mode,
			u.State, u.Visibility, strings.Join(u.Platforms, ","))
		if u.Mode == store.ModeMirror {
			fmt.Fprintf(a.out, "fetch: %s\n", u.FetchMode)
		}
		if u.Prefix != "" {
			fmt.Fprintf(a.out, "prefix: %s\nkeys: %s\n", u.Prefix, strings.Join(u.Keys, ","))
		}
		if u.Credential != "" {
			fmt.Fprintf(a.out, "credential: %s\n", u.Credential)
		}
		if len(u.DuckDBVersions) > 0 { // spec 0053 phase 4b: its own matrix; none: the server's
			fmt.Fprintf(a.out, "duckdb versions: %s\n", strings.Join(u.DuckDBVersions, ","))
		}
		if u.RemoteKista { // spec 0039: its names route answered kista's shape
			fmt.Fprintln(a.out, "remote kista: true")
		}
		if u.BundleID != "" {
			fmt.Fprintf(a.out, "last bundle: %s (made %s)\n", u.BundleID, ts(u.BundleCreatedAt))
		}
		for _, e := range u.Entries {
			fmt.Fprintf(a.out, "extension: %s %s%s\n", e.Name, strings.Join(e.Versions, ","), map[bool]string{true: " (eager)"}[e.Eager])
		}
		if u.AnyMirror() { // spec 0039: the names its "*" took
			fmt.Fprintf(a.out, "discovered: %d names (upstream names)\n", len(u.Discovered))
		}
		if !u.RequestedAt.IsZero() {
			fmt.Fprintf(a.out, "run: requested %s\n", ts(u.RequestedAt))
		}
		if u.LastRun != "" {
			fmt.Fprintf(a.out, "last run: %s\n", u.LastRun)
		}
		if line := upstream.OlderThanSource(u.LastRun); line != "" { // spec 0046
			fmt.Fprintln(a.out, line)
		}
	}
	switch {
	case sub == "add" && len(pos) == 1:
		sp := upstream.Spec{Name: pos[0], Kind: *kind, Prefix: *prefix, Keys: commaList(*keys),
			Platforms: commaList(*platforms), Visibility: store.Private, Mode: *mode, Credential: *cred, FetchMode: *fetch,
			DuckDBVersions: commaList(*duckdbVersions)}
		if *public {
			sp.Visibility = store.Public
		}
		for _, n := range commaList(*extensions) {
			sp.Entries = append(sp.Entries, store.UpstreamEntry{Name: n})
		}
		u, err := a.svc.Upstreams.Add(ctx, a.actor, sp)
		if err != nil {
			return err
		}
		a.logf("upstream add %s (%s)", u.Name, u.Kind)
	case sub == "list" && len(pos) == 0:
		us, err := a.svc.Upstreams.List(ctx, a.actor)
		if err != nil {
			return err
		}
		// spec 0053 phase 5b-1: the id last, which names its source once it is removed (upstream-id:<id>; phase 5b-5)
		a.table("NAME\tKIND\tMODE\tSTATE\tVISIBILITY\tEXTENSIONS\tLAST RUN\tID", func(w io.Writer) {
			for _, u := range us {
				last := "-"
				if !u.LastRunAt.IsZero() {
					last = ts(u.LastRunAt)
				}
				m := u.Mode
				if u.FetchMode == store.FetchLazy {
					m += " (lazy)"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\n", u.Name, u.Kind, m, u.State, u.Visibility, len(u.Entries), last, u.ID)
			}
		})
	case sub == "show" && len(pos) == 1:
		u, err := a.svc.Upstreams.Get(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		show(u)
	case sub == "remove" && len(pos) == 1:
		if err := a.svc.Upstreams.Remove(ctx, a.actor, pos[0], 0); err != nil {
			return err
		}
		a.logf("upstream remove %s", pos[0])
	case (sub == "pause" || sub == "resume" || sub == "public" || sub == "private") && len(pos) == 1:
		vis, state := map[string]string{"public": store.Public, "private": store.Private}[sub],
			map[string]string{"pause": store.UpstreamPaused, "resume": store.UpstreamActive}[sub]
		if _, err := a.svc.Upstreams.Set(ctx, a.actor, pos[0], vis, state, 0); err != nil {
			return err
		}
		a.logf("upstream %s %s", sub, pos[0])
	case sub == "credential" && len(pos) == 2:
		name := pos[1]
		if name == "-" {
			name = ""
		}
		if _, err := a.svc.Upstreams.SetCredential(ctx, a.actor, pos[0], name, 0); err != nil {
			return err
		}
		a.logf("upstream credential %s %s", pos[0], pos[1])
	case sub == "duckdb-versions" && len(pos) == 2: // spec 0053 phase 4b
		var vs []string
		if pos[1] != "-" {
			vs = commaList(pos[1])
		}
		if _, err := a.svc.Upstreams.SetDuckDBVersions(ctx, a.actor, pos[0], vs, 0); err != nil {
			return err
		}
		a.logf("upstream duckdb-versions %s %s", pos[0], pos[1])
	case sub == "fetch" && len(pos) == 2:
		if _, err := a.svc.Upstreams.SetFetchMode(ctx, a.actor, pos[0], pos[1], 0); err != nil {
			return err
		}
		a.logf("upstream fetch %s %s", pos[0], pos[1])
	case sub == "names" && len(pos) == 1: // spec 0039 PR 2
		u, err := a.svc.Upstreams.Get(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		for _, n := range u.Discovered {
			fmt.Fprintln(a.out, n)
		}
	case sub == "credentials" && len(pos) == 0:
		a.table("NAME\tKIND\tPREFIXES\tPUBLIC", func(w io.Writer) {
			for _, i := range a.svc.Upstreams.Credentials.Infos() {
				fmt.Fprintf(w, "%s\t%s\t%s\t%v\n", i.Name, i.Kind, strings.Join(i.Prefixes, ","), i.AllowPublic)
			}
		})
		// spec 0053 phase 5b-4: the credential rows a server administrator writes, each with the
		// upstreams that name it ("-": none does)
		rows, err := a.svc.Credentials.List(ctx, a.actor)
		if err != nil {
			return err
		}
		if len(rows) > 0 {
			fmt.Fprintln(a.out)
			a.table("ROW\tPREFIX\tTOKEN HOST\tPUBLIC\tUSED BY", func(w io.Writer) {
				for _, c := range rows {
					host := ""
					if tu, err := url.Parse(c.TokenURL); err == nil {
						host = tu.Host
					}
					used := make([]string, len(c.UsedBy))
					for i, u := range c.UsedBy {
						used[i] = u.Upstream
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%v\t%s\n", c.Name, c.Prefix, host, c.AllowPublic, cmp.Or(strings.Join(used, ","), "-"))
				}
			})
		}
	case sub == "sync" && len(pos) == 1:
		if _, err := a.svc.Upstreams.Sync(ctx, a.actor, pos[0], *dryRun); err != nil {
			return err
		}
		a.logf("upstream sync %s (dry run: %v): a running kista serve takes it", pos[0], *dryRun)
	case sub == "licenses" && len(pos) == 1:
		if *sync {
			if err := a.svc.Licenses.Sync(ctx, a.actor, pos[0]); err != nil {
				return err
			}
			a.logf("upstream licenses %s: a running kista serve takes the relay", pos[0])
		}
		at, res, err := a.svc.Licenses.LastSync(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		label := "last relay"
		if *sync {
			label = "previous relay" // the one requested has not run yet
		}
		if res == nil {
			fmt.Fprintf(a.out, "%s: never\n", label)
			return nil
		}
		fmt.Fprintf(a.out, "%s: %s\n", label, ts(at))
		if res.Error != "" {
			fmt.Fprintf(a.out, "error: %s\n", res.Error)
		}
		for _, k := range slices.Sorted(maps.Keys(res.Counts)) {
			fmt.Fprintf(a.out, "%s: %d\n", k, res.Counts[k])
		}
		for _, r := range res.Refused {
			fmt.Fprintf(a.out, "refused: %s %s (%s): %s\n", r.Name, r.ID, r.Rule, r.Reason)
		}
	case sub == "cells" && len(pos) == 1:
		var after [3]string
		// spec 0053 phase 4c: an outcome no cell records is refused before the table
		if *outcome != "" && !upstream.CellOutcome(*outcome) {
			return fmt.Errorf("%w: -outcome is one of %s", errUsage, strings.Join(append(upstream.CellOutcomes(), upstream.NotAsked), ", "))
		}
		// the first page before the table: an unknown upstream or a refusal fails the command (exit 1);
		// a later page's failure is printed where it stopped
		cs, err := a.svc.Upstreams.Cells(ctx, a.actor, pos[0], *outcome, after, 500)
		if err != nil {
			return err
		}
		a.table("DUCKDB\tPLATFORM\tNAME\tOUTCOME\tFETCHED\tDETAIL", func(w io.Writer) {
			for first := true; ; first = false {
				if !first {
					if cs, err = a.svc.Upstreams.Cells(ctx, a.actor, pos[0], *outcome, after, 500); err != nil {
						fmt.Fprintf(w, "error: %v\n", err)
						return
					}
				}
				for _, c := range cs {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", c.DuckDBVersion, c.Platform, c.Name, c.Outcome, ts(c.FetchedAt), c.Detail)
				}
				if len(cs) < 500 {
					return
				}
				l := cs[len(cs)-1]
				after = [3]string{l.DuckDBVersion, l.Platform, l.Name}
			}
		})
	default:
		return errUsage
	}
	return nil
}

func (a *adminCmd) upstreamItem(ctx context.Context, what, sub string, args []string) error {
	fs := flag.NewFlagSet("upstream "+what, flag.ContinueOnError)
	versions := fs.String("versions", "", "")
	eager := fs.Bool("eager", false, "")
	pos, err := flags(fs, args)
	if err != nil || len(pos) != 2 || (sub != "add" && sub != "remove") {
		return errUsage
	}
	if what != "extension" && (*versions != "" || *eager) {
		return errUsage
	}
	name, item := pos[0], pos[1]
	up := a.svc.Upstreams
	switch what + " " + sub {
	case "extension add":
		_, err = up.PutEntry(ctx, a.actor, name, store.UpstreamEntry{Name: item, Versions: commaList(*versions), Eager: *eager})
	case "extension remove":
		err = up.RemoveEntry(ctx, a.actor, name, item)
	case "platform add":
		err = up.AddPlatform(ctx, a.actor, name, item)
	case "platform remove":
		err = up.RemovePlatform(ctx, a.actor, name, item)
	case "key add":
		err = up.AddKey(ctx, a.actor, name, item)
	case "key remove":
		err = up.RemoveKey(ctx, a.actor, name, item)
	}
	if err != nil {
		return err
	}
	a.logf("upstream %s %s %s %s", what, sub, name, item)
	return nil
}

func (a *adminCmd) events(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
	server := fs.Bool("server", false, "")
	kind := fs.String("kind", "", "")
	subject := fs.String("subject", "", "")
	actor := fs.String("actor", "", "")
	since := fs.String("since", "", "")
	limit := fs.Int("limit", 100, "")
	follow := fs.Bool("follow", false, "")
	format := fs.String("format", "table", "")
	pos, err := flags(fs, args)
	if err != nil || sub != "list" || (*server) == (len(pos) == 1) || len(pos) > 1 || (*format != "table" && *format != "jsonl") {
		return errUsage
	}
	tenantID := audit.ServerTenant
	if !*server {
		t, _, err := a.svc.Tenants.Show(ctx, a.actor, pos[0]) // spec 0019: a tombstone's events too
		if err != nil {
			return err
		}
		tenantID = t.ID
	}
	f := store.EventFilter{Kind: *kind, Subject: *subject, Actor: *actor, Limit: *limit}
	if *since != "" {
		if f.Since, err = time.Parse(time.RFC3339Nano, *since); err != nil {
			return fmt.Errorf("%w: -since is an RFC 3339 time", errUsage)
		}
	}
	header := true
	print := func(evs []store.Event) {
		if *format == "jsonl" {
			for _, e := range evs {
				b, err := json.Marshal(map[string]any{"id": e.ID, "at": e.At.UTC().Format(time.RFC3339Nano), "kind": e.Kind, "v": e.V,
					"outcome": e.Outcome, "actor": e.Actor, "actor_name": e.ActorName, "subject": e.Subject,
					"data": json.RawMessage(e.Data), "client": e.Client, "request": e.Request})
				if err == nil {
					fmt.Fprintln(a.out, string(b))
				}
			}
			return
		}
		w := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
		if header {
			fmt.Fprintln(w, "AT\tKIND\tOUTCOME\tACTOR\tSUBJECT\tDATA")
			header = false
		}
		for _, e := range evs {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", e.At.UTC().Format(time.RFC3339), e.Kind, e.Outcome, e.Actor, e.Subject, e.Data)
		}
		w.Flush()
	}
	if !*follow {
		evs, err := a.svc.Store.ListEvents(ctx, tenantID, f)
		if err != nil {
			return err
		}
		print(evs)
		return nil
	}
	// -follow: oldest first, as the API's order=asc reads (spec 0040)
	f.Limit = 1000
	if f.Since.IsZero() {
		f.Since = time.Now().Add(-time.Minute)
	}
	pause := func(ctx context.Context) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Second):
			return true
		}
	}
	return followEvents(ctx, a.svc.Store, tenantID, f, a.cfg.EventSettings().Settle, time.Now, pause, print)
}

// followEvents prints a tenant's events as they settle (spec 0040, as the API's order=asc reads do):
// each read stops settle behind now, since the writer commits events in batches; a full page goes on
// from its last event at once, a short one pauses and goes on from the time it covered. It returns
// when pause says to stop.
func followEvents(ctx context.Context, st *store.Store, tenantID string, f store.EventFilter, settle time.Duration,
	now func() time.Time, pause func(context.Context) bool, print func([]store.Event)) error {
	f.Ascending = true
	for {
		f.Until = now().Add(-settle)
		var evs []store.Event
		if !f.AfterAt.After(f.Until) { // a cursor past the covered time (the clock moved back) waits
			var err error
			if evs, err = st.ListEvents(ctx, tenantID, f); err != nil {
				return err
			}
			print(evs)
		}
		if len(evs) == f.Limit {
			l := evs[len(evs)-1]
			f.AfterAt, f.AfterID = l.At, l.ID
			continue
		}
		if f.Until.After(f.AfterAt) {
			f.AfterAt, f.AfterID = f.Until, ""
		}
		if !pause(ctx) {
			return nil
		}
	}
}

// blobVerify checks every record of the storage domain against its object (spec 0018).
func (a *adminCmd) blobVerify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("blob verify", flag.ContinueOnError)
	full := fs.Bool("full", false, "")
	mark := fs.Bool("mark", false, "")
	unmark := fs.Bool("unmark", false, "")
	conc := fs.Int("concurrency", 4, "")
	if pos, err := flags(fs, args); err != nil || len(pos) != 0 || *conc < 1 || *conc > 32 || (*mark || *unmark) && !*full {
		return errUsage
	}
	svc, err := app.BlobService(ctx, a.cfg, a.svc.Store, slog.New(slog.DiscardHandler))
	if err != nil {
		return err
	}
	defer func() { _ = svc.Close() }()
	domains := svc.Domains()
	problem := func(p blob.Problem) {
		note := ""
		switch {
		case p.Marked:
			note = " (marked)"
		case p.Unmarked:
			note = " (unmarked)"
		case p.WasMarked:
			note = " (marked before: served 503)"
		}
		fmt.Fprintf(a.out, "%s\t%s\t%s\t%s\t%s%s\n", p.Domain, p.BodyHash, p.StreamHash, p.Outcome, p.Detail, note)
	}
	var bad []string
	results := make([]blob.VerifyResult, 0, len(domains))
	for _, d := range domains {
		r, err := svc.Verify(ctx, d, blob.VerifyOptions{Full: *full, Mark: *mark, Unmark: *unmark, Concurrency: *conc, Problem: problem})
		if eerr := app.VerifyEvent(context.WithoutCancel(ctx), a.svc.Store, a.actor.String(), r, err); eerr != nil {
			fmt.Fprintf(a.errw, "domain %s: recording the pass: %v\n", d, eerr)
		}
		if err != nil {
			fmt.Fprintf(a.errw, "domain %s: %v\n", d, err)
		}
		if err != nil || !r.Clean() {
			bad = append(bad, d)
		}
		results = append(results, r)
	}
	a.table("DOMAIN\tCHECKED\tOK\tSKIPPED\tMARKED-OK\tMISSING\tSHORT\tLONG\tCORRUPT\tRECORD\tUNREADABLE\tMARKED\tUNMARKED\tBYTES", func(w io.Writer) {
		for _, r := range results {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\n", r.Domain, r.Checked, r.OK, r.Skipped, r.MarkedOK,
				r.Missing, r.Short, r.Long, r.Corrupt, r.Record, r.Unreadable, r.Marked, r.Unmarked, r.Bytes)
		}
	})
	if len(bad) > 0 {
		return fmt.Errorf("storage domain(s) %s: not every body is present, intact and served", strings.Join(bad, ", "))
	}
	return nil
}

// blobGC runs a collection of the storage domain now (spec 0016), a dry run unless -apply.
func (a *adminCmd) blobGC(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("blob gc", flag.ContinueOnError)
	apply := fs.Bool("apply", false, "")
	force := fs.Bool("force", false, "")
	if pos, err := flags(fs, args); err != nil || len(pos) != 0 {
		return errUsage
	}
	if *apply && a.cfg.GCSettings().Interval == 0 && !*force {
		return errors.New("gc.interval is 0: replicas may run a version that does not claim streams; " +
			"set gc.interval once every replica runs this one, or add -force")
	}
	svc, err := app.BlobService(ctx, a.cfg, a.svc.Store, slog.New(slog.DiscardHandler))
	if err != nil {
		return err
	}
	defer func() { _ = svc.Close() }()
	host, _ := os.Hostname()
	if len(host) > 64 {
		host = host[:64]
	}
	c := app.Collector(a.cfg, a.svc.Store, svc, "cli:"+host+"/"+store.NewID(), slog.New(slog.NewTextHandler(a.errw, nil)))
	domains := svc.Domains()
	var failed []string
	a.table("DOMAIN\tBUILDS\tBODIES\tMARKED\tSTREAMS\tICONS\tTMP\tUPLOADS\tATTACHMENTS\tBYTES", func(w io.Writer) {
		for _, d := range domains {
			r, err := c.Pass(ctx, d, !*apply)
			switch {
			case r.Skipped:
				fmt.Fprintf(w, "%s\tskipped: another replica is collecting it\n", d)
			default:
				fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\n", d, r.Builds, r.Bodies, r.Marked, r.Streams, r.Icons, r.Tmp, r.Uploads, r.Attachments,
					r.Bytes)
			}
			if err != nil {
				failed = append(failed, d)
				fmt.Fprintf(a.errw, "domain %s: %v\n", d, err)
			}
		}
	})
	if len(failed) > 0 {
		return fmt.Errorf("the collection of %s stopped on an error", strings.Join(failed, ", "))
	}
	if !*apply {
		fmt.Fprintln(a.out, "a dry run: nothing was deleted (-apply to collect)")
	}
	return nil
}

// deletionKeys prints the keys a deleted tenant leaves in its key sources, for the operator to
// retire there (spec 0019).
func (a *adminCmd) deletionKeys(d store.Deletion) {
	if len(d.Keys) == 0 {
		return
	}
	fmt.Fprintln(a.out, "keys to retire in their key sources:")
	a.table("KIND\tID\tFINGERPRINT\tSIGNER", func(w io.Writer) {
		for _, k := range d.Keys {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", k.Kind, k.ID, k.Fingerprint, k.SignerRef)
		}
	})
}

func tsOpt(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return ts(t)
}

// bundle is spec 0014's site side.
func (a *adminCmd) bundle(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("bundle "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	names := fs.String("upstream", "", "")
	out := fs.String("o", "", "")
	dryRun := fs.Bool("dry-run", false, "")
	limit := fs.Int("limit", 50, "")
	planFile := fs.String("plan", "", "")
	keyFile := fs.String("key", "", "")
	unsigned := fs.Bool("unsigned", false, "")
	syncFirst := fs.Bool("sync", false, "")
	withLicenses := fs.Bool("licenses", false, "")
	holder := fs.String("license-holder", "", "")
	var private keyFlags
	fs.Var(&private, "private", "")
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	if *holder != "" && sub != "plan" || *withLicenses && sub != "plan" && sub != "export" {
		return fmt.Errorf("%w: -licenses is for bundle plan and export, -license-holder for bundle plan", errUsage)
	}
	switch {
	case sub == "export" && len(pos) == 0:
		if *planFile == "" || *out == "" || (*keyFile == "") == !*unsigned {
			return fmt.Errorf("%w: bundle export needs -plan, -o, and -key or -unsigned", errUsage)
		}
		return a.bundleExport(ctx, *planFile, *keyFile, *out, upstream.ExportOptions{Private: private, Sync: *syncFirst,
			Licenses: *withLicenses})
	case sub == "import" && len(pos) == 1:
		return a.bundleImport(ctx, pos[0], upstream.ImportOptions{Upstreams: commaList(*names),
			DryRun: *dryRun, BundleKeys: a.cfg.BundleKeys(),
			// the same managed bound as an upload's: no bundle is read past bundles.max_size
			MaxBytes: int64(a.cfg.Bundles.Settings().MaxSize)})
	case sub == "list" && len(pos) == 0:
		is, err := a.svc.Upstreams.Imports(ctx, a.actor, *limit)
		if err != nil {
			return err
		}
		a.table("ID\tSTARTED\tSTATE\tDRY RUN\tMANIFEST\tCREATED", func(w io.Writer) {
			for _, i := range is {
				fmt.Fprintf(w, "%s\t%s\t%s\t%t\t%s\t%s\n", i.ID, ts(i.StartedAt), importState(i), i.DryRun, i.ManifestID, ts(i.ManifestCreatedAt))
			}
		})
	case sub == "show" && len(pos) == 1:
		i, err := a.svc.Upstreams.GetImport(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(a.out, "import       %s\nstate        %s\ndry run      %t\nmanifest     %s (created %s, sha256 %s)\n",
			i.ID, importState(i), i.DryRun, i.ManifestID, ts(i.ManifestCreatedAt), i.ManifestSHA256)
		fmt.Fprintf(a.out, "exporter     %s\nbundle key   %s\ninput sha256 %s\nstarted      %s by %s\n",
			i.Exporter, i.BundleKey, i.InputSHA256, ts(i.StartedAt), i.Actor)
		if !i.FinishedAt.IsZero() {
			fmt.Fprintf(a.out, "finished     %s\n", ts(i.FinishedAt))
		}
		var counts any
		if json.Unmarshal([]byte(i.Counts), &counts) == nil {
			b, _ := json.MarshalIndent(counts, "", "  ")
			fmt.Fprintf(a.out, "counts       %s\n", b)
		}
	case sub == "reset" && len(pos) == 1:
		u, err := a.svc.Upstreams.ResetBundle(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		a.logf("bundle reset %s (it last imported %s)", u.Name, orNone(u.BundleID))
	case sub == "plan" && len(pos) == 0:
		if *holder != "" && !*withLicenses {
			return fmt.Errorf("%w: -license-holder needs -licenses", errUsage)
		}
		plan, err := a.svc.Upstreams.Plan(ctx, a.actor, upstream.PlanTargets{Upstreams: commaList(*names),
			Licenses: *withLicenses, LicenseHolder: *holder}, a.cfg.BundleKeys())
		if err != nil {
			return err
		}
		data, err := json.MarshalIndent(plan, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		if *out == "" {
			_, err = a.out.Write(data)
			return err
		}
		if err := os.WriteFile(*out, data, 0o644); err != nil {
			return err
		}
		cells := 0
		for _, s := range plan.Sources {
			cells += len(s.Cells)
		}
		a.logf("bundle plan: %d sources, %d cells -> %s", len(plan.Sources), cells, *out)
		return nil
	default:
		return errUsage
	}
	return nil
}

// errExportFailed ends an export some source of which failed as a whole.
var errExportFailed = errors.New("a source of the plan failed as a whole: see above")

// bundleExport writes a bundle answering a plan: to a temporary file beside the output, linked
// when complete, so an interrupted export leaves no output.
func (a *adminCmd) bundleExport(ctx context.Context, planFile, keyFile, out string, o upstream.ExportOptions) (err error) {
	if o.Plan, err = os.ReadFile(planFile); err != nil {
		return err
	}
	if keyFile != "" {
		kb, err := os.ReadFile(keyFile)
		if err != nil {
			return err
		}
		if o.Key, err = bundle.ParsePrivateKey(kb); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s exists, or cannot be checked: %v", out, err)
	}
	svc, err := app.BlobService(ctx, a.cfg, a.svc.Store, slog.New(slog.NewTextHandler(a.errw, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err != nil {
		return err
	}
	defer func() { _ = svc.Close() }()
	a.svc.WithBlob(svc)
	tmp, err := os.CreateTemp(filepath.Dir(out), ".kista-bundle-*")
	if err != nil {
		return err
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()
	host, _ := os.Hostname()
	o.Holder = fmt.Sprintf("admin/%s/%d", host, os.Getpid())
	o.PublicURL, o.Version = a.cfg.Serve.PublicURL, "kista "+app.Version
	if o.Layout, err = app.Layout(ctx, a.cfg, a.svc.Store); err != nil { // spec 0051: both forms of an own channel
		return err
	}
	res, err := a.svc.Upstreams.Export(ctx, a.actor, tmp, o)
	if err != nil {
		return err
	}
	// the bundle stays the owner's (0600, as created): it is as sensitive as the site's configuration
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// a link never replaces a file that appeared at the output meanwhile
	if err := os.Link(tmp.Name(), out); err != nil {
		return err
	}
	signed := "unsigned: kista bundle sign signs it"
	if res.BundleKey != "" {
		signed = "signed with " + res.BundleKey
	}
	a.logf("bundle export: %s, %d files, %d bytes, %s -> %s", res.ID, res.Files, res.Bytes, signed, out)
	a.table("KIND\tPREFIX\tFROM\tCOUNTS\tBYTES\tERROR", func(w io.Writer) {
		for _, s := range res.Sources {
			why := ""
			if s.Error != "" {
				why = fmt.Sprintf("%q", s.Error) // it may quote a remote answer
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\n", s.Kind, orNone(s.Prefix), orNone(s.From), countsText(s.Counts), s.Bytes, why)
		}
	})
	for _, s := range res.Sources {
		for _, k := range s.Keys {
			fmt.Fprintf(a.out, "  %s lists key %s\n", s.Prefix, k)
		}
		for _, p := range s.Problems {
			fmt.Fprintf(a.out, "  %s %s %s %s: %s %q\n", orNone(s.Prefix), p.DuckDBVersion, p.Platform, p.Name, p.Outcome, p.Detail)
		}
		// the exporter sees what leaves: each licence's name and holder
		for _, l := range s.Licenses {
			fmt.Fprintf(a.out, "  %s licence %s, holder %q %q, expires %s\n", s.Prefix, l.Name, l.HolderID, l.Holder, ts(l.ExpiresAt))
		}
		if s.LicensesLeftOut > 0 {
			fmt.Fprintf(a.out, "  %s: %d licences over %d left out\n", s.Prefix, s.LicensesLeftOut, bundle.MaxLicenses)
		}
	}
	if res.LicenseNote != "" {
		fmt.Fprintln(a.out, res.LicenseNote)
	}
	fmt.Fprintf(a.out, "plan sha256 %s\nmanifest sha256 %s\nsha256 %s\n", res.PlanSHA256, res.ManifestSHA256, res.SHA256)
	if res.Failed() {
		return errExportFailed
	}
	return nil
}

// errImportFailed ends an import some target of which failed, or whose bundle stopped early.
var errImportFailed = errors.New("the import did not complete: see above")

// bundleImport imports a bundle from a file, standard input ("-") or an object the operator
// uploaded to the storage domain's imports/ prefix ("blob:default/imports/<name>").
func (a *adminCmd) bundleImport(ctx context.Context, src string, o upstream.ImportOptions) error {
	svc, err := app.BlobService(ctx, a.cfg, a.svc.Store, slog.New(slog.NewTextHandler(a.errw, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err != nil {
		return err
	}
	defer func() { _ = svc.Close() }()
	a.svc.WithBlob(svc)
	var in io.Reader
	switch {
	case src == "-":
		in = a.in
	case strings.HasPrefix(src, "blob:"):
		domain, name, ok := strings.Cut(strings.TrimPrefix(src, "blob:"), "/imports/")
		if !ok {
			return fmt.Errorf("%w: blob:default/imports/<name>", errUsage)
		}
		rc, _, err := svc.OpenImport(ctx, domain, name)
		if err != nil {
			return err
		}
		defer rc.Close()
		in = rc
	default:
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	host, _ := os.Hostname()
	o.Holder = fmt.Sprintf("admin/%s/%d", host, os.Getpid())
	res, err := a.svc.Upstreams.Import(ctx, a.actor, in, o)
	if err != nil {
		return err
	}
	i := res.Import
	what := "bundle import"
	if i.DryRun {
		what = "bundle import (dry run)"
	}
	a.logf("%s: %s, manifest %s, %s", what, i.ID, i.ManifestID, i.State)
	a.table("TARGET\tSTATUS\tCOUNTS\tDETAIL", func(w io.Writer) {
		for _, t := range res.Targets {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", t.Upstream, t.Status, countsText(t.Result.Counts), t.Detail)
		}
	})
	for _, t := range res.Targets {
		for _, p := range t.Result.Problems {
			fmt.Fprintf(a.out, "  %s %s %s %s: %s %s\n", t.Upstream, p.DuckDBVersion, p.Platform, p.Name, p.Outcome, p.Detail)
		}
	}
	if l := res.Licenses; l != nil {
		fmt.Fprintf(a.out, "licences: %s\n", countsText(l.Counts))
		for _, r := range l.Refused {
			fmt.Fprintf(a.out, "  licence %s %s: %s %q\n", r.Name, r.ID, r.Rule, r.Reason)
		}
		if l.Error != "" {
			fmt.Fprintf(a.out, "  licences not stored: %q\n", l.Error)
		}
	}
	if res.Unplanned > 0 {
		fmt.Fprintf(a.out, "%d cells of the bundle are in no target's matrix\n", res.Unplanned)
	}
	for _, l := range res.LeftOut { // spec 0046
		fmt.Fprintf(a.out, "source %s %s was left out: package type %s is not known here (upgrade this kista)\n", l.Kind, l.Prefix, l.PackageType)
	}
	if res.Skipped > 0 {
		fmt.Fprintf(a.out, "%d bytes of entries were read through\n", res.Skipped)
	}
	if res.Problem != "" {
		fmt.Fprintf(a.out, "the import stopped (%s): %q\n", res.Stop, res.Problem)
	}
	if i.InputSHA256 != "" {
		fmt.Fprintf(a.out, "input sha256 %s\n", i.InputSHA256)
	}
	if i.State != store.ImportDone || res.Licenses != nil && res.Licenses.Error != "" {
		return errImportFailed
	}
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func importState(i store.BundleImport) string {
	if i.Interrupted {
		return "failed (interrupted)"
	}
	return i.State
}

func countsText(c map[string]int) string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, c[k]))
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}

// bootstrap applies, plans, accepts or re-arms the configuration's bootstrap section (spec 0020
// phase 4a), as the OS user.
func (a *adminCmd) bootstrap(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("bootstrap", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dry := fs.Bool("dry-run", false, "")
	adopt := fs.Bool("adopt", false, "")
	accept := fs.Bool("accept", false, "")
	rearm := fs.Bool("rearm", false, "")
	pos, err := flags(fs, args)
	if err != nil || len(pos) != 0 || *accept && *rearm || (*accept || *rearm) && (*dry || *adopt) {
		return errUsage
	}
	d := app.BootstrapDeps(a.svc, slog.New(slog.NewTextHandler(a.errw, nil)))
	switch {
	case *rearm:
		if err := bootstrap.Rearm(ctx, d, a.actor); err != nil {
			return err
		}
		a.logf("bootstrap rearm")
		return nil
	case !a.cfg.Bootstrap.Set():
		return errors.New("the config has no bootstrap section")
	case *accept:
		if err := bootstrap.Accept(ctx, d, a.cfg.Bootstrap, a.actor); err != nil {
			return err
		}
		a.logf("bootstrap accept")
		return nil
	}
	host, _ := os.Hostname()
	res, err := bootstrap.Run(ctx, d, a.cfg.Bootstrap, bootstrap.Options{Actor: a.actor, DryRun: *dry, Adopt: *adopt,
		Source: a.cfg.Source, Version: app.Version, Host: host, Holder: host + "/" + store.NewID()})
	for _, i := range res.Plan.Items {
		fmt.Fprintln(a.out, i)
	}
	switch {
	case err != nil:
		return err
	case *dry && len(res.Plan.Refusals()) > 0:
		return fmt.Errorf("%w: %d objects", bootstrap.ErrRefused, len(res.Plan.Refusals()))
	case res.Already:
		fmt.Fprintln(a.out, "bootstrap: applied already")
	case res.Applied:
		a.logf("bootstrap %s", a.cfg.Bootstrap.Tenant.Name)
	}
	return nil
}

// dash is s, or "-" when it is empty: a table cell.
func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// catalogue lists the catalogue as a tenant reads it (spec 0033; spec 0053 phase 5b-5: every
// source's) and the sources it reads, shows one entry, adds a build, purges one, takes back and lifts
// a version, and reads and writes an entry's metadata.
func (a *adminCmd) catalogue(ctx context.Context, sub string, args []string) error {
	fs := flag.NewFlagSet("catalogue", flag.ContinueOnError)
	source := fs.String("source", "", "")
	name := fs.String("name", "", "")
	private := fs.Bool("private", false, "")
	ptype := fs.String("type", "", "")                  // spec 0034: the catalogue's package type
	reason := fs.String("reason", "", "")               // spec 0053 phase 5b-1: a take-back's
	dropReleases := fs.Bool("drop-releases", false, "") // spec 0053 phase 5b-1: a purge's
	// spec 0036: an entry's metadata; spec 0050: its links and its licence text
	iconFile, clearIcon := fs.String("icon", "", ""), fs.Bool("clear-icon", false, "")
	text, clearText := map[string]*string{}, map[string]*bool{}
	for _, m := range metaTextFlags {
		text[m], clearText[m] = fs.String(m, "", ""), fs.Bool("clear-"+m, false, "")
	}
	pos, err := flags(fs, args)
	if err != nil {
		return err
	}
	typ, err := pkgtype.Parse(*ptype)
	if err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	metaFlags := set["icon"] || *clearIcon
	edit := metaEdit{iconFile: *iconFile, clearIcon: *clearIcon, text: map[string]*string{}, clear: map[string]bool{}}
	for _, m := range metaTextFlags {
		if set[m] && *clearText[m] {
			return errUsage // two flags that contradict
		}
		if set[m] {
			edit.text[m] = text[m]
		}
		edit.clear[m] = *clearText[m]
		metaFlags = metaFlags || set[m] || *clearText[m]
	}
	if sub == "purge" && set["type"] { // spec 0053 phase 5b-1: a purge by build id takes no package type
		return fmt.Errorf("%w: catalogue purge <build-id> takes no -type: the id names the build, whatever its type", errUsage)
	}
	if *reason != "" && sub != "take-back" || *dropReleases && sub != "purge" ||
		(sub == "take-back" || sub == "lift" || sub == "purge") && (*source != "" || *name != "" || *private) ||
		sub == "take-backs" && *private ||
		metaFlags && sub != "meta" || sub == "meta" && (*source != "" || *name != "" || *private || *reason != "") ||
		set["icon"] && (*clearIcon || *iconFile == "") {
		return errUsage // a flag another subcommand takes, or two that contradict
	}
	if sub == "sources" && len(set) > 0 { // every source, whatever its type
		return errUsage
	}
	switch {
	case sub == "sources" && len(pos) == 1: // spec 0053 phase 5b-5 (P24)
		srcs, err := a.svc.Releases.CatalogueSources(ctx, a.actor, pos[0])
		if err != nil {
			return err
		}
		a.table("SOURCE\tKIND\tNAME\tOWN\tREMOVED\tUPSTREAM", func(w io.Writer) {
			for _, x := range srcs {
				up := "-"
				if x.UpstreamKind != "" {
					up = x.UpstreamKind + " " + x.Mode + " " + x.FetchMode + " " + x.Visibility
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%t\t%t\t%s\n", x.Label(), x.Kind, x.Name, x.Own, x.Removed, up)
			}
		})
	case sub == "meta" && len(pos) == 3:
		return a.catalogueMeta(ctx, pos, typ, metaFlags, edit)
	case sub == "meta" && len(pos) == 2: // spec 0053 phase 5b-6: the server's, any source (an upstream's, a deleted tenant's)
		return a.catalogueMeta(ctx, append([]string{""}, pos...), typ, metaFlags, edit)
	case sub == "take-back" && len(pos) == 3 && *reason != "": // spec 0053 phase 5b-1: the server's, any source
		tb, err := a.svc.Releases.TakeBack(ctx, a.actor, "", pos[0], typ, pos[1], pos[2], *reason)
		if err != nil {
			return err
		}
		switch {
		case tb.Already && len(tb.Rows) == 0:
			fmt.Fprintln(a.errw, "the version was taken back already, with this reason")
		case tb.Already: // taken back again: the rows take this reason and actor (a new reason is served and told)
			a.logf("catalogue take-back %s %s %s again, its rows taking this reason (%d rows)", pos[0], pos[1], pos[2], len(tb.Rows))
		default:
			a.logf("catalogue take-back %s %s %s (%d rows, %d builds)", pos[0], pos[1], pos[2], len(tb.Rows), len(tb.Builds))
		}
	case sub == "take-backs" && len(pos) == 0:
		f := store.TakeBackFilter{Source: *source, Name: *name}
		if set["type"] {
			f.PackageType = typ
		}
		rows, err := a.svc.Releases.TakeBacks(ctx, a.actor, "", f)
		if err != nil {
			return err
		}
		a.table("SOURCE\tNAME\tVERSION\tPLATFORM\tBODY\tBY\tTAKEN\tREASON", func(w io.Writer) {
			for _, r := range rows {
				body := r.BodyHash
				if len(body) > 12 {
					body = body[:12]
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Label, r.Name, r.Version, dash(r.Platform), dash(body),
					r.By, ts(r.At), r.Reason)
			}
		})
	case sub == "lift" && len(pos) == 3: // spec 0053 phase 5b-1: the server's alone
		l, err := a.svc.Releases.LiftTakeBack(ctx, a.actor, pos[0], typ, pos[1], pos[2])
		if err != nil {
			return err
		}
		a.logf("catalogue lift %s %s %s (%d rows, %d builds)", pos[0], pos[1], pos[2], len(l.Rows), len(l.Builds))
	case sub == "add" && len(pos) == 2 && *name != "":
		in := a.in
		if pos[1] != "-" {
			f, err := os.Open(pos[1])
			if err != nil {
				return err
			}
			defer f.Close()
			in = f
		}
		svc, err := app.BlobService(ctx, a.cfg, a.svc.Store, slog.New(slog.NewTextHandler(a.errw, &slog.HandlerOptions{Level: slog.LevelWarn})))
		if err != nil {
			return err
		}
		defer func() { _ = svc.Close() }()
		a.svc.WithBlob(svc)
		// the tenant the build arrives in, read first: no failure follows a landed build but
		// placing it
		tn, err := a.svc.Store.GetTenant(ctx, pos[0])
		if err != nil {
			return err
		}
		b, existed, err := a.svc.Releases.AddToCatalogue(ctx, a.actor, pos[0], in, release.AddOptions{Name: *name, PackageType: typ, Private: *private})
		if err != nil {
			return err
		}
		if existed {
			fmt.Fprintln(a.errw, "the catalogue already holds the build")
		} else {
			a.logf("catalogue add %s %s %s %s %s", pos[0], b.Name, b.PackageVersion, b.Platform, b.Slot())
		}
		fmt.Fprintln(a.out, b.ID)
		// spec 0053 phase 5a-3: the tenant's own source is placed at its arrival, as a publication
		// is, by the channels whose rules or follows take it; a failure is the placement pass's to
		// finish
		placed, err := a.svc.Releases.PlaceBuild(ctx, tn.ID, b)
		if err != nil {
			fmt.Fprintf(a.errw, "placing it: %v (the placement pass finishes it)\n", err)
			return nil
		}
		for _, p := range placed {
			a.logf("placed in %s (%s)", p.Channel, p.State)
		}
	case sub == "purge" && len(pos) == 1: // spec 0053 phase 5b-1: the server's, any source's build
		b, dropped, err := a.svc.Releases.PurgeBuild(ctx, a.actor, pos[0], *dropReleases)
		if err != nil {
			return err
		}
		label, err := a.svc.Store.SourceLabel(ctx, b.Source)
		if err != nil {
			label = b.Source
		}
		a.logf("catalogue purge %s %s %s %s %s %s (%d releases dropped)", b.ID, label, b.Name, b.PackageVersion, b.Platform, b.Slot(), len(dropped))
	case sub == "list" && len(pos) == 1:
		var sources []string
		if *source != "" {
			sources = []string{*source}
		}
		es, err := a.svc.Releases.Catalogue(ctx, a.actor, pos[0], typ, sources, *name)
		if err != nil {
			return err
		}
		a.table("SOURCE\tNAME\tVERSIONS\tRULES\tTAKEN BACK", func(w io.Writer) {
			for _, e := range es {
				var rules []string
				for ch, mode := range e.Rules {
					rules = append(rules, ch+"="+mode)
				}
				slices.Sort(rules)
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", e.Source, e.Name, strings.Join(e.Versions, " "), dash(strings.Join(rules, " ")),
					dash(strings.Join(e.Withdrawn, " ")))
			}
		})
	case sub == "show" && len(pos) == 3:
		vs, err := a.svc.Releases.CatalogueVersions(ctx, a.actor, pos[0], typ, pos[1], pos[2])
		if err != nil {
			return err
		}
		m, err := a.svc.Releases.EntryMeta(ctx, a.actor, pos[0], typ, pos[1], pos[2]) // spec 0036
		if err != nil {
			return err
		}
		// the build's id last: what catalogue purge takes
		a.table("VERSION\tPLATFORM\tSLOT\tBODY\tVISIBILITY\tORIGIN\tCREATED\tRELEASED IN\tTAKEN BACK\tREASON\tID", func(w io.Writer) {
			for _, v := range vs {
				for _, b := range v.Builds {
					var in []string
					for _, p := range b.Placed {
						in = append(in, p.Channel+"("+p.State+")")
					}
					taken, why := "-", "-"
					if b.Withdrawn() { // spec 0053 phase 5b-1: its take-back's reason goes with the mark
						taken, why = ts(b.WithdrawnAt), dash(b.WithdrawnReason)
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.Version, b.Platform, b.Slot(), b.BodyHash[:12], b.Visibility,
						b.Origin, ts(b.CreatedAt), dash(strings.Join(in, " ")), taken, why, b.ID)
				}
			}
		})
		a.printMeta(m, false) // after the table, whose first line is its header
	default:
		return errUsage
	}
	return nil
}

// metaTextFlags are the text members of an entry's metadata that catalogue meta sets (-<member>
// <value>) and clears (-clear-<member>): the summary (spec 0036), the links and the licence text
// (spec 0050).
var metaTextFlags = []string{"summary", "docs", "homepage", "repository", "license"}

// metaEdit is what catalogue meta's flags ask for: a text member set (text) or cleared (clear), a
// new icon's file or the icon cleared.
type metaEdit struct {
	text      map[string]*string
	clear     map[string]bool
	iconFile  string
	clearIcon bool
}

// catalogueMeta prints an entry's metadata or, given a flag, writes it (spec 0036): it reads the
// current metadata and writes the whole of it, a member not named keeping its value (the icon by
// its hash).
func (a *adminCmd) catalogueMeta(ctx context.Context, pos []string, typ string, write bool, e metaEdit) error {
	cur, err := a.svc.Releases.EntryMeta(ctx, a.actor, pos[0], typ, pos[1], pos[2])
	if err != nil {
		return err
	}
	if !write {
		a.printMeta(cur, true)
		return nil
	}
	w := release.MetaWrite{}
	for m, f := range map[string]struct {
		cur string
		out **string
	}{"summary": {cur.Summary, &w.Summary}, "docs": {cur.Docs, &w.Docs}, "homepage": {cur.Homepage, &w.Homepage},
		"repository": {cur.Repository, &w.Repository}, "license": {cur.License, &w.License}} {
		switch {
		case e.text[m] != nil:
			*f.out = e.text[m]
		case e.clear[m]:
		default:
			*f.out = &f.cur
		}
	}
	switch {
	case e.iconFile != "":
		f, err := os.Open(e.iconFile)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(f, a.svc.Releases.Meta.Icon.MaxBytes+1))
		f.Close()
		if err != nil {
			return err
		}
		svc, err := app.BlobService(ctx, a.cfg, a.svc.Store, slog.New(slog.NewTextHandler(a.errw, &slog.HandlerOptions{Level: slog.LevelWarn})))
		if err != nil {
			return err
		}
		defer func() { _ = svc.Close() }()
		a.svc.WithBlob(svc)
		w.Icon = &release.IconInput{ContentType: icon.ContentType, Data: data}
	case e.clearIcon:
	case cur.IconSHA256 != "":
		w.Icon = &release.IconInput{Keep: cur.IconSHA256}
	}
	v, err := a.svc.Releases.SetEntryMeta(ctx, a.actor, pos[0], typ, pos[1], pos[2], w)
	if err != nil {
		return err
	}
	a.logf("catalogue meta %s", strings.Join(slices.DeleteFunc(slices.Clone(pos), func(s string) bool { return s == "" }), " "))
	a.printMeta(v, true)
	return nil
}

// printMeta prints an entry's metadata: its summary, its icon, its links and its licence text, and
// with who, who wrote it last.
func (a *adminCmd) printMeta(m release.EntryMetaView, who bool) {
	fmt.Fprintf(a.out, "summary: %s\n", dash(m.Summary))
	if m.IconSHA256 == "" {
		fmt.Fprintln(a.out, "icon: -")
	} else {
		fmt.Fprintf(a.out, "icon: %s %dx%d\n", m.IconSHA256, m.IconWidth, m.IconHeight)
	}
	fmt.Fprintf(a.out, "docs: %s\nhomepage: %s\nrepository: %s\nlicense: %s\n", dash(m.Docs), dash(m.Homepage), dash(m.Repository),
		dash(m.License))
	if who && m.SetBy != "" {
		fmt.Fprintf(a.out, "set: %s by %s\n", ts(m.SetAt), m.SetBy)
	}
}

// channelOrder prints a tenant's channels' order of a type, one chain per line, sets one chain, or
// clears it (spec 0043).
func (a *adminCmd) channelOrder(ctx context.Context, tenant, typ string, chain []string, clear bool) error {
	if len(chain) > 0 || clear {
		var edges []store.OrderEdge
		for i := 1; i < len(chain); i++ {
			edges = append(edges, store.OrderEdge{Channel: chain[i-1], Next: chain[i]})
		}
		if _, err := a.svc.Tenants.SetChannelOrder(ctx, a.actor, tenant, typ, edges, ""); err != nil {
			return err
		}
		a.logf("channel order %s %s", tenant, dash(strings.Join(chain, " -> ")))
		return nil
	}
	edges, err := a.svc.Tenants.ChannelOrder(ctx, a.actor, tenant, typ)
	if err != nil {
		return err
	}
	for _, c := range chains(edges) {
		fmt.Fprintln(a.out, strings.Join(c, " -> "))
	}
	return nil
}

// chains are an order's chains, each from its first stage (a channel with a next and no previous),
// by the first stage's name.
func chains(edges []store.OrderEdge) [][]string {
	next, prev := map[string]string{}, map[string]bool{}
	for _, e := range edges {
		next[e.Channel], prev[e.Next] = e.Next, true
	}
	var out [][]string
	for _, e := range edges { // by channel
		if prev[e.Channel] {
			continue
		}
		c := []string{e.Channel}
		for n := next[e.Channel]; n != ""; n = next[n] {
			c = append(c, n)
		}
		out = append(out, c)
	}
	return out
}

// channelFollow lists a channel's follows, follows a source in a mode (spec 0053 phase 4c: auto or
// manual; "" keeps a follow's, auto for a new one), or stops following it (spec 0033).
func (a *adminCmd) channelFollow(ctx context.Context, sub string, pos []string, mode string) error {
	t, c, err := splitPath(pos[0])
	if err != nil {
		return err
	}
	var vs []release.FollowView
	switch {
	case sub == "unfollow":
		if err := a.svc.Releases.RemoveFollow(ctx, a.actor, t, c, pos[1]); err != nil {
			return err
		}
		a.logf("channel unfollow %s/%s %s", t, c, pos[1])
		return nil
	case len(pos) == 2:
		v, err := a.svc.Releases.SetFollow(ctx, a.actor, t, c, pos[1], mode)
		if err != nil {
			return err
		}
		a.logf("channel follow %s/%s %s (%s)", t, c, pos[1], v.Mode)
		vs = []release.FollowView{v}
	default:
		if vs, err = a.svc.Releases.Follows(ctx, a.actor, t, c); err != nil {
			return err
		}
	}
	// spec 0053 phase 4d: a name a follow loses is an event (follow.skip, events list), not a column
	a.table("SOURCE\tMODE\tSET BY\tSET AT", func(w io.Writer) {
		for _, v := range vs {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", v.Source, v.Mode, v.SetBy, ts(v.SetAt))
		}
	})
	return nil
}

// tenantLimits prints a tenant's limits, or sets those whose flags are given (spec 0038): a flag left
// out changes nothing, an empty one is refused.
func (a *adminCmd) tenantLimits(ctx context.Context, fs *flag.FlagSet, tenant string, values map[string]*string) error {
	set := map[string]int64{}
	var bad error
	fs.Visit(func(f *flag.Flag) {
		v, ok := values[f.Name]
		if !ok || bad != nil {
			return
		}
		if *v == "" {
			bad = fmt.Errorf("%w: tenant limits: -%s is empty: give a number, unlimited or default", errUsage, f.Name)
			return
		}
		set[f.Name], bad = store.ParseLimit(f.Name, *v)
	})
	if bad != nil {
		return bad
	}
	_, l, err := a.svc.Tenants.TenantLimits(ctx, a.actor, tenant)
	if err != nil {
		return err
	}
	if len(set) > 0 {
		before := l.Set
		if _, l, err = a.svc.Tenants.SetTenantLimits(ctx, a.actor, tenant, set, ""); err != nil {
			return err
		}
		var changed []string // only what changed
		for _, n := range store.LimitNames {
			if v := l.Set.Get(n); v != before.Get(n) {
				changed = append(changed, fmt.Sprintf("%s %v", n, tenants.LimitValue(v)))
			}
		}
		if len(changed) > 0 {
			a.logf("tenant limits %s %s", tenant, strings.Join(changed, ", "))
		}
	}
	a.table("LIMIT\tSET\tIN FORCE\tUSED", func(w io.Writer) {
		for _, n := range store.LimitNames {
			fmt.Fprintf(w, "%s\t%v\t%d\t%d\n", n, tenants.LimitValue(l.Set.Get(n)), l.Limit.Get(n), l.Used.Get(n))
		}
	})
	return nil
}
