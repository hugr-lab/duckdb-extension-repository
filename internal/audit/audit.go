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
	"tenant.create": {"name", "display_name", "storage_domain", "holder_id"},
	"tenant.holder": {"old", "new"}, // the holder its licences must name (spec 0028)
	// a change of its limits (spec 0038): for each changed, its stored value before and after and the
	// value in force after
	"tenant.limits":  {"bytes", "channels", "upstreams", "publishers"},
	"tenant.suspend": {},
	"tenant.resume":  {},
	"tenant.read":    {"state"}, // a distribution admin's read of the tenant (spec 0037)
	"tenant.delete":  {"channels", "suspended_at", "keys", "min_suspended"},
	"tenant.purge":   {"rows", "passes", "late", "error"},
	"version.add":    {"version", "kind", "c_apis"},
	"version.c_apis": {"version", "c_api"},
	// reserved names (spec 0030): a version's core extensions, an administrator's
	"reserved.add":    {"version", "kind", "source", "package_type", "names", "forced", "tenants", "skipped"}, // source and type before names: a cut keeps them
	"reserved.sync":   {"error"},                                                                              // a failed community sync pass (spec 0030 part 3)
	"reserved.remove": {"name", "sources", "package_type"},
	"server.start":    {"version", "schema", "digests", "changed"},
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
	// attestation keys and feeds (spec 0011)
	"attestation_key.add":      {"key", "fingerprint", "scheme", "state"},
	"attestation_key.activate": {"key", "fingerprint", "from", "forced"},
	"attestation_key.retire":   {"key", "fingerprint", "from", "forced"},
	"feed.add":                 {"name", "url", "credential", "kinds", "readers", "offer", "channels", "keys", "mode", "export", "via"},
	"feed.remove":              {"name", "documents", "export"},
	"feed.change":              {"name", "change"},
	"feed.run":                 {"feed", "counts", "refused", "error", "bundle", "dry_run"},
	// client keys (spec 0049): never the signer reference
	"client_key.add":    {"key", "fingerprint", "scheme", "protection"},
	"client_key.retire": {"key", "fingerprint"},
	// a tenant's credentials (spec 0049): nothing in one is a secret; a change names the members that moved
	"credential.add":    {"name", "token_url", "client_id", "scope", "audience", "prefix", "key", "fingerprint"},
	"credential.change": {"name", "token_url", "client_id", "scope", "audience", "prefix", "key", "fingerprint", "changed"},
	"credential.remove": {"name"},
	// identity
	"issuer.add":              {"name", "url", "algorithms"},
	"issuer.remove":           {"name", "url"},
	"issuer.console.set":      {"issuer", "client_id", "audience"},
	"issuer.console.remove":   {"issuer", "client_id", "audience"},
	"audience.add":            {"audience"},
	"audience.remove":         {"audience"},
	"grant.add":               {"principal", "verbs", "channel", "extension", "extension_group", "package_type"},
	"grant.remove":            {"principal", "verbs", "channel", "extension", "extension_group", "package_type"},
	"attachment.add":          {"body_hash", "kind", "origin", "size"},
	"attachment.remove":       {"body_hash", "kind", "origin", "size", "statement"},
	"attachment.change":       {"body_hash", "kind", "origin", "change", "statement"},
	"extension_group.add":     {"name", "description"},
	"extension_group.remove":  {"name", "description", "members"},
	"extension_group.change":  {"description"},
	"extension_group.members": {"added", "removed", "package_type"},
	"publisher.add":           {"name", "id", "distributor"},                     // spec 0033 phase B: a distributor's publisher made marked; spec 0037: its id
	"publisher.remove":        {"name", "id", "purged", "kept"},                  // spec 0033 phase A2: the held entries purged (how many) and kept, revoked
	"publisher.change":        {"name", "license_keys", "distributor", "before"}, // spec 0033 phase B: a distributor's mark
	"publisher.key.add":       {"publisher", "key", "fingerprint", "type", "title", "expires_at"},
	"publisher.key.remove":    {"publisher", "key", "fingerprint", "type", "title", "purge_held", "purged", "kept"},
	// releases
	"release.add":       {"release", "name", "version", "platform", "slot", "body_hash", "visibility", "current", "shadows"},
	"release.publish":   {"release", "name", "version", "platform", "slot", "body_hash", "visibility", "current", "shadows", "provenance"},
	"release.promote":   {"releases", "name", "from_channel", "version", "shadows", "provenance"},
	"release.place":     {"releases", "name", "version", "source", "placed", "early"}, // spec 0033: by hand, auto or manual; early (A2)
	"catalogue.arrival": {"build", "name", "version", "platform", "slot", "body_hash", "source", "visibility", "package_type", "available_at", "provenance"},
	"catalogue.purge":   {"build", "name", "version", "platform", "slot", "body_hash", "package_type", "reason", "key"},
	// spec 0033 phase A2: a source's hold (with how many held entries a raise held longer), or a channel's
	"catalogue.hold": {"source", "channel", "hold", "before", "held"},
	// spec 0033 phase B: a version withdrawn from a distributor's publisher (how many of the tenant's
	// channels it bumped)
	"catalogue.withdrawn": {"source", "name", "version", "reason", "builds", "channels", "package_type"},
	// spec 0036: an entry's metadata written (the new summary, "" cleared; the icons' hashes, "" for
	// none; spec 0050: the new links and licence text, "" for none; a signed write's key
	// fingerprint); refused as stale, or failed after its icon was
	// uploaded, with the reason and how many such (the asynchronous writer's count)
	// the members that identify the write come first: an event over MaxData keeps its first fields,
	// and must not lose key or package_type to long text
	"catalogue.meta": {"source", "name", "key", "package_type", "reason", "count", "icon", "icon_before", "summary", "license",
		"docs", "homepage", "repository"},
	"follow.set":        {"source"},
	"follow.clear":      {"source"},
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
	"upstream.add":      {"name", "kind", "prefix", "channel", "mode", "fetch", "visibility", "keys", "platforms", "extensions", "credential", "revocations"},
	"upstream.remove":   {"name"},
	"upstream.change":   {"name", "change", "value", "versions", "allow_reserved", "eager", "visibility", "state"},
	"upstream.release":  {"upstream", "release", "name", "version", "platform", "slot", "body_hash", "url", "key", "bundle", "trigger"},
	"upstream.rejected": {"upstream", "duckdb_version", "platform", "name", "outcome"},
	"upstream.run":      {"upstream", "dry_run", "counts", "error", "bundle"},
	// spec 0039: the switch applying a remote's revocations (and how many stored revocations were not
	// applied yet); a revocation applied (blocked or yanked, with the remote's state and reason);
	// an administrator's lift (how many releases it restored)
	"upstream.revocations":     {"upstream", "upstream_id", "revocations", "pending"},
	"upstream.revocation":      {"upstream", "upstream_id", "name", "version", "platform", "body_hash", "action", "state", "reason", "yanked"},
	"upstream.revocation.lift": {"upstream", "upstream_id", "build", "body_hash", "state", "restored"},
	// licences (spec 0012): refused last, since a truncated event keeps its first fields
	"license.import": {"name", "license", "issuer", "holder", "plan", "expires_at", "replaced", "package_type", "source"},
	"license.change": {"name", "license", "visibility", "replaced", "upstream", "package_type", "source"},
	"license.remove": {"name", "license", "reason", "package_type", "source"},
	"license.sync":   {"upstream", "counts", "error", "refused"},
	// spec 0037: an import refused by the rule older
	"license.refused": {"name", "license", "issuer", "rule", "source", "count"},
	// spec 0035 phase 2: an entry holding a licence served publicly in a channel, once per act (advisory)
	"license.public_warning": {"name", "source", "package_type", "channel", "act"},
	// bundles (spec 0014): targets last, since a truncated event keeps its first fields; a bundle's
	// licences (spec 0021) before them
	"bundle.import":          {"import", "manifest", "created_at", "exporter", "bundle_key", "input_sha256", "dry_run", "state", "licenses", "targets"},
	"bundle.reset":           {"upstream", "feed", "manifest", "created_at"},
	"bundle.upload":          {"upload", "size", "sha256", "chunk_size", "dry_run", "upstreams", "feeds", "any_tenant"},
	"bundle.upload_complete": {"upload", "retry"},
	"bundle.upload_abort":    {"upload"},
	"bundle.upload_fail":     {"upload", "import", "error"},
	"bundle.upload_expire":   {"upload", "state"},
	// the configuration's bootstrap (spec 0020 phase 4a)
	"bootstrap.apply":  {"tenant", "digest", "source", "version", "host", "created"}, // created last: a long list is cut first
	"bootstrap.accept": {"tenant", "digest", "previous"},
	"bootstrap.rearm":  {"tenant", "digest"},
	"bundle.export":    {"plan", "manifest", "manifest_sha256", "bundle_key", "counts"},
	"shadow.add":       {"name"},
	"source.set":       {"name", "source", "before", "arrival", "mode"},
	"release.source":   {"release", "name", "before", "source"}, // written before spec 0033 (slots per source); kept for old events
	"source.clear":     {"name", "before"},
	"shadow.remove":    {"name"},
	"auth.failure":     {"reason", "route", "count"},
	"authz.refused":    {"route", "verb", "status", "count", "name", "source", "entry", "operation", "name_unverified", "reason", "host"}, // spec 0037: a licence write refused, what it was; a taken name or key; spec 0044: a host off egress.hosts
	"install":          {"release", "source", "name", "version", "platform", "duckdb_version", "body_hash", "user_agent"},
	"extension.use":    {"version", "platform", "duckdb_version", "license", "status", "events"},
	"usage.forward":    {"upstream", "sent", "skipped", "failed"},
	"usage.receive":    {"day", "part", "parts", "sender", "reports", "dropped"},
	"audit.dropped":    {"counts", "sink"},
	"storage.gc":       {"domain", "builds", "bodies", "marked", "streams", "icons", "tmp", "attachments", "uploads", "chunks", "bytes", "claims", "resolved", "dry_run", "error"},
	"storage.verify": {"domain", "full", "mark", "unmark", "checked", "ok", "skipped", "marked_ok", "missing", "short", "long",
		"corrupt", "record", "unreadable", "marked", "unmarked", "bytes", "error"},
	"audit.sink":     {"sink", "state", "class", "status"},
	"request.failed": {"route", "status", "count"},
	// spec 0041: a version waiting under a manual rule (or a follow's acting as manual), told once per
	// version, with the version the channel holds from the source and the rule's mode
	"source.waiting": {"source", "version", "current", "mode", "package_type"},
	// spec 0041: an administrator's decision on the queue written (before: the version or situation
	// of the one it replaced) or removed
	"decision.set":   {"id", "kind", "source", "version", "situation", "package_type", "before"},
	"decision.clear": {"id", "kind", "source", "version", "situation", "package_type"},
	// spec 0050: a file of a channel's index that is not served, because what a writer must not leave
	// out (a part's revoked rows, an info's withdrawals, a root's names) does not fit the format's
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
	case "release.promote", "release.place", "extension.use", "source.set", "source.clear", "license.public_warning", "source.waiting",
		"release.retire", "retention.pin", "retention.unpin":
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
	case "upstream.release", "install":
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
	case "bundle.import", "bundle.export", "bundle.upload", "bundle.upload_complete", "bundle.upload_abort", "bundle.upload_fail",
		"bundle.upload_expire", "bootstrap.apply", "bootstrap.accept", "bootstrap.rearm":
		return "tenant:<name>"
	case "bundle.reset":
		return "upstream:<name> or feed:<name>"
	case "reserved.add":
		return "version:<name>, reserved:<name> or sync:community"
	case "reserved.sync":
		return "sync:community"
	case "reserved.remove":
		return "reserved:<name>"
	case "license.sync", "usage.forward":
		return "upstream:<name>"
	case "catalogue.hold":
		return "upstream:<name>, publisher:<name>, channel:<channel> or tenant:<name>"
	}
	if strings.HasPrefix(string(k), "publisher.key.") {
		return "publisher:<name>/key:<id>"
	}
	prefix, _, _ := strings.Cut(string(k), ".")
	return map[string]string{"tenant": "tenant:<name>", "audience": "tenant:<name>", "version": "version:<name>",
		"channel": "channel:<channel>", "key": "channel:<channel>/key:<id>", "issuer": "issuer:<name>", "grant": "grant:<id>",
		"publisher": "publisher:<name>", "release": release, "usage": "channel:<channel>", "block": "block:<body hash>", "upstream": "upstream:<name>",
		"shadow": "shadow:<name>", "extension_group": "extension-group:<name>", "attachment": "ext:<name>/attachment:<id>",
		"attestation_key": "attestation-key:<id>", "client_key": "client-key:<id>", "credential": "credential:<name>", "feed": "feed:<name>", "license": "license:<name>", "catalogue": "ext:<name>",
		"follow": "channel:<channel>"}[prefix]
}

// ServingKinds are the kinds the serving plane writes under a channel's subject, their actor the
// serving caller (an installing principal, with its name and address): a channel's administrators
// never read them (spec 0041). internal/serve's events are checked against it by a test.
var ServingKinds = []Kind{"install", "extension.use", "usage.receive"}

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
