// Package audit holds kista's events (spec 0010): the catalogue of kinds and their fields, the
// request's context (client address, request id, the actor's display name), and building an event's
// data. Events are written by the store in the transaction of the change they record (Tx.Event).
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
)

// ServerTenant is the tenant id of server-level events: never a tenant's.
const ServerTenant = "00000000-0000-0000-0000-000000000000"

// Outcomes.
const (
	OK      = "ok"
	Refused = "refused"
	Failed  = "failed"
)

// Duration is d as the docs and the configuration write it: 8760h, 30m, 1m30s (never 8760h0m0s).
func Duration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// MaxData is the most bytes an event's data takes; a larger one keeps its first fields.
const MaxData = 16 << 10

// --- the request's context ---

type ctxKey int

const requestKey ctxKey = 0

// Request is what a request tells its events: the client address, the request id, and the token's
// display name for its principal.
type Request struct {
	Client    string // the client address after the trusted proxies, not reduced
	ID        string
	ActorName string
}

// WithRequest records a request's facts for the events it causes.
func WithRequest(ctx context.Context, r Request) context.Context {
	return context.WithValue(ctx, requestKey, r)
}

// FromContext returns the request's facts (zero outside a request).
func FromContext(ctx context.Context) Request {
	r, _ := ctx.Value(requestKey).(Request)
	return r
}

// WithActorName adds the token's display name to the request's facts.
func WithActorName(ctx context.Context, name string) context.Context {
	r := FromContext(ctx)
	r.ActorName = name
	return WithRequest(ctx, r)
}

// Client reduction modes (events.client_addresses).
const (
	ClientFull      = "full"
	ClientTruncated = "truncated"
	ClientNone      = "none"
)

// ReduceClient reduces a client address for an event: an IPv4-mapped address is unmapped; IPv4 is
// cut to /24, IPv6 to /48, and an IPv6 address embedding IPv4 (6to4, NAT64, Teredo) to the
// embedded address's /24.
func ReduceClient(addr, mode string) string {
	if addr == "" || mode == ClientNone {
		return ""
	}
	a, err := netip.ParseAddr(addr)
	if err != nil {
		if ap, err2 := netip.ParseAddrPort(addr); err2 == nil {
			a = ap.Addr()
		} else {
			return ""
		}
	}
	a = a.Unmap().WithZone("")
	if mode == ClientFull {
		return a.String()
	}
	if a.Is6() {
		if v4 := egress.Embedded(a); len(v4) > 0 {
			a = v4[0]
		}
	}
	bits := 48
	if a.Is4() {
		bits = 24
	}
	p, _ := a.Prefix(bits)
	return p.String()
}

// --- the catalogue ---

// Kind is an event's kind (spec 0010's catalogue, version 1).
type Kind string

// Version is the catalogue's version, recorded with every event.
const Version = 1

// Kinds and the data fields each may carry. A field outside its kind's list never reaches an event
// (Data refuses it), so secrets cannot by construction.
var catalogue = map[Kind][]string{
	// tenants and server
	"tenant.create": {"name", "display_name"},
	// a change of its limits (spec 0038): for each changed, its stored value before and after and the
	// value in force after
	"tenant.limits":  {"channels"},
	"tenant.suspend": {},
	"tenant.resume":  {},
	"tenant.delete":  {"channels", "suspended_at", "keys", "min_suspended"},
	"tenant.purge":   {"rows", "passes", "late", "error"},
	"version.add":    {"version", "kind", "c_apis"},
	"version.c_apis": {"version", "c_api"},
	"server.start":   {"version", "schema", "digests", "changed", "client_key"},
	// a key source weaker than a vault or a KMS, at every start (spec 0026)
	"signer.source.weak": {"source", "kind", "protection"},
	// channels and keys
	"channel.create":   {"name", "kind", "package_type"},
	"channel.versions": {"added", "removed"},
	"channel.order":    {"before", "after", "package_type"}, // spec 0043: the order's edges before and after
	"key.add":          {"key", "fingerprint", "scheme", "state", "protection"},
	"key.activate":     {"key", "fingerprint", "from", "forced"},
	"key.retire":       {"key", "fingerprint", "from", "forced"},
	"key.resign":       {"key", "fingerprint", "signatures"},
	// the server's credential rows (spec 0049; spec 0053 phase 5b-4: server events): nothing in one is
	// a secret; a change names the members that moved
	"credential.add":    {"name", "token_url", "client_id", "scope", "audience", "prefix", "allow_public"},
	"credential.change": {"name", "token_url", "client_id", "scope", "audience", "prefix", "allow_public", "changed"},
	"credential.remove": {"name"},
	// identity
	"issuer.add":            {"name", "url", "algorithms"},
	"issuer.remove":         {"name", "url"},
	"issuer.console.set":    {"issuer", "client_id", "audience"},
	"issuer.console.remove": {"issuer", "client_id", "audience"},
	"audience.add":          {"audience"},
	"audience.remove":       {"audience"},
	"grant.add":             {"principal", "verbs", "channel", "extension", "extension_group", "package_type"},
	"grant.remove":          {"principal", "verbs", "channel", "extension", "extension_group", "package_type"},
	// documents (spec 0011; spec 0053 phase 5b-2: a source's entry's, written by the source or the
	// server; a tenant's own act told in the tenant, the server's at the server and in the source's
	// tenant; the collector's removal of a server's document at the server, by system:gc): the source
	// as its writer names it, the writer; a publisher key's: its id and fingerprint
	"attachment.add":    {"source", "body_hash", "kind", "written_by", "size", "package_type", "key", "fingerprint"},
	"attachment.remove": {"source", "body_hash", "kind", "written_by", "size", "package_type"},
	"attachment.change": {"source", "body_hash", "kind", "written_by", "package_type", "change"},
	// spec 0053 phase 5b-2: a server administrator made an entry's documents visible to a tenant, or
	// no longer: told in that tenant, at the server and in the source's own tenant (these two naming
	// the tenant), so a source learns who sees its documents
	"documents.set":           {"source", "name", "package_type", "tenant"},
	"documents.clear":         {"source", "name", "package_type", "tenant"},
	"extension_group.add":     {"name", "description"},
	"extension_group.remove":  {"name", "description", "members"},
	"extension_group.change":  {"description"},
	"extension_group.members": {"added", "removed", "package_type"},
	// spec 0053 phase 5a-3: the tenant's publisher keys (publisher.add and publisher.remove went with
	// publishers); phase 5b-1: a removal with take_back_since, the time and how many versions it took
	// back (each told as catalogue.withdrawn)
	"publisher.key.add":    {"key", "fingerprint", "type", "title", "expires_at"},
	"publisher.key.remove": {"key", "fingerprint", "type", "title", "take_back_since", "taken_back"},
	// releases (spec 0053 phase 4d: a build reaches a channel by a placement only)
	"release.place": {"releases", "name", "version", "source", "placed"}, // spec 0033: by hand, auto or manual
	// spec 0053 phase 4b: an upstream's build says its upstream, url, the key that verified it
	// (upstream_key), trigger and bundle; phase 5a-3: a publisher key's publication, the key's id and
	// fingerprint (an event's key is always a key's id)
	"catalogue.arrival": {"build", "name", "version", "platform", "slot", "body_hash", "source", "visibility", "package_type", "provenance",
		"key", "fingerprint", "upstream", "url", "upstream_key", "trigger", "bundle"},
	// spec 0053 phase 5b-1: a tombstone; its source, and how many dead releases the server's purge of a
	// taken-back build dropped first (each told as release.purge in its channel's tenant)
	"catalogue.purge": {"build", "source", "name", "version", "platform", "slot", "body_hash", "package_type", "releases"},
	// spec 0033 phase A2: a channel's hold (spec 0053 phase 4d: a source's goes)
	"catalogue.hold": {"channel", "hold", "before"},
	// spec 0053 phase 5b-1: a version of a source taken back (spec 0033 phase B's withdrawal), told in
	// the source's tenant and at the server (who took it back, the builds it marked, the rows it wrote
	// or gave a new reason, how many channels it bumped; already: taken back again, a new reason), and
	// to every other tenant whose channels hold its builds (by system:take-back, without who took it
	// back; its builds and channels there); its lift (a server administrator's) likewise (the lists
	// last: an event over MaxData keeps its first fields)
	"catalogue.withdrawn": {"source", "name", "version", "package_type", "reason", "by", "already", "channels", "builds", "rows"},
	"catalogue.lift":      {"source", "name", "version", "package_type", "by", "channels", "builds", "rows"},
	// spec 0036: an entry's metadata written (the new summary, "" cleared; the icons' hashes, "" for
	// none; spec 0050: the new links and licence text, "" for none; a signed write's key, its id and
	// fingerprint); refused as stale, or failed after its icon was
	// uploaded, with the reason and how many such (the asynchronous writer's count)
	// the members that identify the write come first: an event over MaxData keeps its first fields,
	// and must not lose key or package_type to long text
	"catalogue.meta": {"source", "name", "key", "fingerprint", "package_type", "reason", "count", "icon", "icon_before", "summary", "license",
		"docs", "homepage", "repository"},
	// spec 0053: a follow's mode (and the one it had); a follow ended, and why when its source was
	// removed (a passthrough channel then serves nothing); a name a follow loses to another rule (the
	// winning source), told once per new build (spec 0053 phase 4d: an event, not a row)
	"follow.set":   {"source", "mode", "before"},
	"follow.clear": {"source", "reason"},
	// spec 0053 phase 5b-6 (P25): a passthrough channel's upstream made unfit by a server
	// administrator's change (the channel serves nothing), and fit again
	"follow.unfit":      {"source", "reason"},
	"follow.fit":        {"source"},
	"follow.skip":       {"source", "name", "reason", "winner", "package_type"},
	"release.yank":      {"release", "name", "version", "platform"},
	"release.deprecate": {"release", "name", "version", "platform"},
	"release.activate":  {"release", "name", "version", "platform"},
	"release.current":   {"release", "name", "version", "platform"},
	"release.public":    {"release", "name", "version", "platform"},
	"release.private":   {"release", "name", "version", "platform"},
	"release.restore":   {"release", "name", "version", "platform"}, // spec 0042: a retired release restored
	// spec 0042: a version's releases retired in a channel, by the retention pass or the line act
	"release.retire": {"version", "releases", "lines", "by"},
	// spec 0042: retention rules (a tenant's default or a channel's own: before, after, the channel's
	// in force), pins, the line act, and a pass that changed something or failed in a channel
	"retention.set":   {"before", "after", "in_force"},
	"retention.pin":   {"id", "version", "duckdb_version", "reason"},
	"retention.unpin": {"id", "version", "duckdb_version", "reason"},
	"retention.line":  {"duckdb_version", "name", "retired", "kept", "withdrawn", "pins_removed"},
	"retention.run":   {"retired", "purged", "failed"},
	// a purge: an administrator's, or the retention pass's (spec 0042: reason retention), and the pins it removed
	"release.purge":     {"release", "name", "version", "platform", "slot", "body_hash", "reason", "pins_removed"},
	"block.add":         {"body_hash", "reason"},
	"block.remove":      {"body_hash"},
	"upstream.add":      {"name", "kind", "prefix", "mode", "fetch", "visibility", "keys", "platforms", "extensions", "credential", "duckdb_versions"},
	"upstream.remove":   {"name", "id"},
	"upstream.change":   {"name", "change", "value", "versions", "eager", "visibility", "state"},
	"upstream.rejected": {"upstream", "duckdb_version", "platform", "name", "outcome"},
	"upstream.run":      {"upstream", "dry_run", "counts", "error", "bundle"},
	// licences (spec 0012): refused last, since a truncated event keeps its first fields
	"license.import": {"name", "license", "issuer", "holder", "plan", "expires_at", "replaced", "package_type", "source"},
	"license.change": {"name", "license", "visibility", "replaced", "upstream", "package_type", "source"},
	"license.remove": {"name", "license", "reason", "package_type", "source"},
	"license.sync":   {"upstream", "counts", "error", "refused"},
	// spec 0037: an import refused by the rule older
	"license.refused": {"name", "license", "issuer", "rule", "source", "count"},
	// bundles (spec 0014): targets last, since a truncated event keeps its first fields; a bundle's
	// licences (spec 0021) before them
	"bundle.import":          {"import", "manifest", "created_at", "exporter", "bundle_key", "input_sha256", "dry_run", "state", "licenses", "targets"},
	"bundle.reset":           {"upstream", "manifest", "created_at"},
	"bundle.upload":          {"upload", "size", "sha256", "chunk_size", "dry_run", "upstreams"},
	"bundle.upload_complete": {"upload", "retry"},
	"bundle.upload_abort":    {"upload"},
	"bundle.upload_fail":     {"upload", "import", "error"},
	"bundle.upload_expire":   {"upload", "state"},
	// the configuration's bootstrap (spec 0020 phase 4a)
	"bootstrap.apply":  {"tenant", "digest", "source", "version", "host", "created"}, // created last: a long list is cut first
	"bootstrap.accept": {"tenant", "digest", "previous"},
	"bootstrap.rearm":  {"tenant", "digest"},
	"bundle.export":    {"plan", "manifest", "manifest_sha256", "bundle_key", "counts"},
	"source.set":       {"name", "source", "before", "mode"},
	"release.source":   {"release", "name", "before", "source"}, // written before spec 0033 (slots per source); kept for old events
	"source.clear":     {"name", "before"},
	"auth.failure":     {"reason", "route", "count"},
	"authz.refused":    {"route", "verb", "status", "count", "reason", "host", "key"}, // spec 0044: a host off egress.hosts; a publisher key's id
	"install":          {"release", "source", "name", "version", "platform", "duckdb_version", "body_hash", "user_agent"},
	"extension.use":    {"version", "platform", "duckdb_version", "license", "status", "events"},
	"audit.dropped":    {"counts", "sink"},
	"storage.gc":       {"domain", "builds", "bodies", "marked", "streams", "icons", "tmp", "attachments", "uploads", "chunks", "bytes", "claims", "resolved", "dry_run", "error"},
	"storage.verify": {"domain", "full", "mark", "unmark", "checked", "ok", "skipped", "marked_ok", "missing", "short", "long",
		"corrupt", "record", "unreadable", "marked", "unmarked", "bytes", "error"},
	"audit.sink":     {"sink", "state", "class", "status"},
	"request.failed": {"route", "status", "count", "key"},
	// spec 0041: a version waiting under a manual rule (or a follow's acting as manual), told once per
	// version, with the version the channel holds from the source and the rule's mode
	"source.waiting": {"source", "version", "current", "mode", "package_type"},
	// spec 0041: an administrator's decision on the queue written (before: the version or situation
	// of the one it replaced) or removed
	"decision.set":   {"id", "kind", "source", "version", "situation", "package_type", "before"},
	"decision.clear": {"id", "kind", "source", "version", "situation", "package_type"},
	// spec 0050: a file of a channel's index that is not served, because what a writer must not leave
	// out (a part's revoked rows, a root's names) does not fit the format's
	// size; told once per file and reason by each replica (advisory)
	"index.refused": {"file", "reason"},
}

// Kinds lists the catalogue: each kind with its fields, sorted by kind.
func Kinds() []KindInfo {
	out := make([]KindInfo, 0, len(catalogue))
	for k, f := range catalogue {
		out = append(out, KindInfo{Kind: k, Subject: SubjectForm(k), Fields: slices.Clone(f)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

// KindInfo describes a kind.
type KindInfo struct {
	Kind    Kind     `json:"kind"`
	Subject string   `json:"subject"`
	Fields  []string `json:"fields"`
}

// SubjectForm is the form of a kind's subject.
func SubjectForm(k Kind) string {
	const release = "channel:<channel>/ext:<name>/release:<id>"
	switch k {
	case "release.place", "extension.use", "source.set", "source.clear", "source.waiting",
		"release.retire", "retention.pin", "retention.unpin", "follow.skip":
		return "channel:<channel>/ext:<name>"
	case "retention.set": // spec 0042: the tenant's default, or a channel's own
		return "tenant:<name> or channel:<channel>"
	case "retention.line", "retention.run":
		return "channel:<channel>"
	case "index.refused": // spec 0050: a name's part or a build's info, or the channel's root
		return "index:<channel>/ext:<name> or index:<channel>"
	case "channel.order": // spec 0043: the order spans the tenant's channels
		return "tenant:<name>"
	case "decision.set", "decision.clear": // spec 0041: a channel's decision, or the tenant's
		return "channel:<channel>/ext:<name> or ext:<name>"
	case "install":
		return release
	case "server.start", "audit.dropped":
		return "server"
	case "storage.gc", "storage.verify":
		return "domain:<domain>"
	case "signer.source.weak":
		return "source:<name>"
	case "audit.sink":
		return "sink:<name>"
	case "auth.failure", "authz.refused", "request.failed":
		return "route:<route>"
	case "bootstrap.apply", "bootstrap.accept", "bootstrap.rearm": // spec 0051: a section without a tenant is the server's
		return "tenant:<name> or server"
	case "publisher.key.add", "publisher.key.remove": // spec 0053 phase 5a-3: the tenant's keys
		return "tenant:<name>"
	// spec 0053 phase 5b-6: a bundle's import, upload and export are the server's
	case "bundle.import":
		return "import:<id>"
	case "bundle.upload", "bundle.upload_complete", "bundle.upload_abort", "bundle.upload_fail", "bundle.upload_expire":
		return "upload:<id>"
	case "bundle.export":
		return "manifest:<id>"
	case "bundle.reset", "license.sync":
		return "upstream:<name>"
	case "catalogue.hold":
		return "channel:<channel>"
	}
	prefix, _, _ := strings.Cut(string(k), ".")
	return map[string]string{"tenant": "tenant:<name>", "audience": "tenant:<name>", "version": "version:<name>",
		"channel": "channel:<channel>", "key": "channel:<channel>/key:<id>", "issuer": "issuer:<name>", "grant": "grant:<id>",
		"release": release, "block": "block:<body hash>", "upstream": "upstream:<name>",
		"extension_group": "extension-group:<name>", "attachment": "ext:<name>/attachment:<id>", "documents": "ext:<name>",
		"credential": "credential:<name>", "license": "license:<name>", "catalogue": "ext:<name>",
		"follow": "channel:<channel>"}[prefix]
}

// ServingKinds are the kinds the serving plane writes under a channel's subject, their actor the
// serving caller (an installing principal, with its name and address): a channel's administrators
// never read them (spec 0041). internal/serve's events are checked against it by a test.
var ServingKinds = []Kind{"install", "extension.use"}

// The actors MaskActor shows as recorded: these exactly, and those with these prefixes (a
// principal's, a publisher key's (publisher:<tenant>), kista's own). The store's filter of masked
// actors reads them too.
var (
	UnmaskedActors   = []string{"", "anonymous"}
	UnmaskedPrefixes = []string{"principal:", "publisher:", "system:"}
)

// MaskActor is an actor as a tenant's readers and a masked sink see it (spec 0010): a principal's,
// a publisher's, kista's own (system:), anonymous and none as recorded; any other (a server
// administrator's, the CLI's, or a role's no longer written, such as a licence manager's before
// spec 0053) shows as "server", masked: its name and address are not shown either.
func MaskActor(actor string) (shown string, masked bool) {
	if slices.Contains(UnmaskedActors, actor) {
		return actor, false
	}
	for _, kind := range UnmaskedPrefixes {
		if strings.HasPrefix(actor, kind) {
			return actor, false
		}
	}
	return MaskedActor, true
}

// MaskedActor is what a masked actor shows as.
const MaskedActor = "server"

// Known reports whether a kind is in the catalogue.
func Known(k Kind) bool { _, ok := catalogue[k]; return ok }

// Data encodes an event's data: only the kind's fields, at most MaxData bytes (a larger one keeps
// its first fields, in the catalogue's order, and "truncated": true). An unknown kind or field is an
// error: a programming error, found by the coverage test.
func Data(k Kind, fields map[string]any) (string, error) {
	allowed, ok := catalogue[k]
	if !ok {
		return "", fmt.Errorf("audit: unknown kind %q", k)
	}
	for f := range fields {
		if !slices.Contains(allowed, f) {
			return "", fmt.Errorf("audit: %s has no field %q", k, f)
		}
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return "", err
	}
	if len(b) <= MaxData {
		return string(b), nil
	}
	kept := map[string]any{"truncated": true}
	for _, f := range allowed {
		v, ok := fields[f]
		if !ok {
			continue
		}
		kept[f] = v
		if b, _ := json.Marshal(kept); len(b) > MaxData {
			delete(kept, f)
			break
		}
	}
	b, err = json.Marshal(kept)
	return string(b), err
}

// DisplayName is a token's display name for events: its name, preferred_username or email claim,
// printable characters only.
func DisplayName(claims map[string]any) string {
	for _, k := range []string{"name", "preferred_username", "email"} {
		if v, ok := claims[k].(string); ok {
			v = strings.Map(func(r rune) rune {
				if unicode.IsPrint(r) {
					return r
				}
				return -1
			}, v)
			if v = strings.TrimSpace(v); v != "" {
				return v
			}
		}
	}
	return ""
}
