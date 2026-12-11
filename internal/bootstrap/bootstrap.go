// Package bootstrap applies the configuration's bootstrap section once (spec 0020 phase 4a): the
// DuckDB versions, the server's credential rows and upstreams (spec 0053 phase 5c-6), and one tenant
// with its audiences, channels (and what each takes: spec 0053 phase 5c-5), keys, issuer, console
// client, grants and publisher keys, made through the services the admin commands call. A section
// without a tenant is the server's: its versions, credential rows and upstreams alone (spec 0051). It
// checks everything before any write, never changes what exists, and records that it was applied.
package bootstrap

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/auth"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential/credspec"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream/upspec"
)

// ErrRefused is a bootstrap that would change what exists: nothing is written.
var ErrRefused = errors.New("bootstrap: refused")

// ErrChanged is a section that differs from the one applied (kista admin bootstrap exits 1).
var ErrChanged = errors.New("bootstrap: the section changed after it was applied")

// Deps are the services the bootstrap acts through.
type Deps struct {
	Store   *store.Store
	Tenants *tenants.Service
	Auth    *tenants.AuthAdmin
	Keys    *keys.Service
	// Upstreams makes the section's upstreams (spec 0024).
	Upstreams *upstream.Service
	// Releases sets what the section's channels take (spec 0053 phase 5c-5): holds, follows, rules.
	Releases *release.Service
	// Credentials makes the section's credential rows (spec 0053 phase 5c-6).
	Credentials *credential.Service
	Log         *slog.Logger
}

// Options say how one run goes.
type Options struct {
	Actor  authz.Actor
	DryRun bool // the plan only: no lease, no write
	// Adopt creates in an existing tenant the bootstrap did not make; a server's section has no tenant,
	// and Adopt changes nothing for it (spec 0053 phase 5c-6)
	Adopt bool
	// Source, Version and Host go into bootstrap.apply: where the configuration came from, which
	// kista applied it, and where.
	Source, Version, Host string
	Holder                string        // the lease holder
	Wait                  time.Duration // for another replica's apply (default 4m)
	Retry                 time.Duration // for a failure that may pass (default 4m)
}

// Action is what the bootstrap does with one object.
type Action string

const (
	Create  Action = "create"
	Add     Action = "add" // a version's C API or a channel's DuckDB versions
	Same    Action = "same"
	Refused Action = "refused"
)

// Item is one object of the plan.
type Item struct {
	Kind, Name string
	Action     Action
	Detail     string
}

func (i Item) String() string {
	s := fmt.Sprintf("%-8s %-16s %s", i.Action, i.Kind, i.Name)
	if i.Detail != "" {
		s += ": " + i.Detail
	}
	return s
}

// Plan is the bootstrap's check of every object it names.
type Plan struct {
	Items        []Item
	TenantExists bool
	// Resumed: the tenant is one an earlier, unfinished run of the bootstrap made.
	Resumed bool
}

// Refusals are the plan's refused items.
func (p Plan) Refusals() []Item {
	var out []Item
	for _, i := range p.Items {
		if i.Action == Refused {
			out = append(out, i)
		}
	}
	return out
}

// Changes reports whether the plan writes anything.
func (p Plan) Changes() bool {
	return slices.ContainsFunc(p.Items, func(i Item) bool { return i.Action == Create || i.Action == Add })
}

// tenantChanges reports whether the plan writes anything in the tenant (versions are the server's).
func (p Plan) tenantChanges() bool {
	return slices.ContainsFunc(p.Items, func(i Item) bool { return (i.Action == Create || i.Action == Add) && i.Kind != "version" })
}

func (p Plan) action(kind, name string) Action {
	for _, i := range p.Items {
		if i.Kind == kind && i.Name == name {
			return i.Action
		}
	}
	return ""
}

// Result is what a run did.
type Result struct {
	Plan    Plan
	Applied bool // this run recorded the bootstrap
	Already bool // it was applied before (by this or another replica)
	Changed bool // the section differs from the one applied
}

// azureVersion and gcpVersion are the key versions signer references carry: a version a redeploy
// renders anew is no change of the section.
var (
	azureVersion = regexp.MustCompile(`/[0-9a-f]{32}$`)
	gcpVersion   = regexp.MustCompile(`/cryptoKeyVersions/\d+$`)
)

func unversioned(ref string) string {
	return gcpVersion.ReplaceAllString(azureVersion.ReplaceAllString(ref, ""), "")
}

// Digest is the SHA-256 of the defaulted section's JSON (a struct, so the YAML's key order does not
// matter), with key versions left out of signer references. It answers the section's JSON too.
func Digest(b config.Bootstrap) (string, string, error) {
	c := b.Defaulted()
	c.Channels = slices.Clone(c.Channels)
	for i := range c.Channels {
		c.Channels[i].Key = unversioned(c.Channels[i].Key)
	}
	data, err := json.Marshal(c)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(data)
	section, err := json.Marshal(b.Defaulted())
	return hex.EncodeToString(sum[:]), string(section), err
}

// Run applies the bootstrap unless it was applied, under the bootstrap lease. With DryRun it only
// checks, and reports whether it was applied. A refusal is ErrRefused, with nothing written.
func Run(ctx context.Context, d Deps, b config.Bootstrap, o Options) (Result, error) {
	digest, section, err := Digest(b)
	if err != nil {
		return Result{}, err
	}
	if o.DryRun {
		res, _, err := applied(ctx, d, digest, section, o)
		if err != nil && !errors.Is(err, ErrChanged) {
			return res, err
		}
		p, cerr := Check(ctx, d, b, o)
		res.Plan = p
		return res, cmpErr(cerr, err)
	}
	if res, done, err := applied(ctx, d, digest, section, o); done || err != nil {
		return res, err
	}
	lctx, release, done, err := lease(ctx, d, o)
	if err != nil {
		return Result{}, err
	}
	if done {
		res, done, err := applied(ctx, d, digest, section, o)
		if !done && err == nil {
			err = errors.New("bootstrap: another replica held the lease and recorded nothing")
		}
		return res, err
	}
	defer release()
	// another replica may have finished between the first look and the lease
	if res, done, err := applied(lctx, d, digest, section, o); done || err != nil {
		return res, err
	}
	deadline := time.Now().Add(orDefault(o.Retry, 4*time.Minute))
	for wait := time.Second; ; wait = min(wait*2, 30*time.Second) {
		res, err := apply(lctx, d, b, digest, section, o)
		if err == nil || !transient(err) || time.Now().Add(wait).After(deadline) {
			return res, err
		}
		d.Log.Warn("bootstrap: trying again", "error", err, "in", wait)
		select {
		case <-lctx.Done():
			return res, cmpErr(context.Cause(lctx), err)
		case <-time.After(wait):
		}
	}
}

func cmpErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func orDefault(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// transient is a failure that may pass: a signer or an issuer not reachable yet (a role not yet
// propagated), the network, a busy database. Anything else is not tried again.
func transient(err error) bool {
	var ne net.Error
	if errors.Is(err, egress.ErrHostNotAllowed) { // spec 0044: the configuration's, until a restart
		return false
	}
	return errors.Is(err, keys.ErrSigner) || errors.Is(err, tenants.ErrIssuerFetch) || errors.Is(err, upstream.ErrSourceFetch) ||
		errors.Is(err, store.ErrBusy) || errors.As(err, &ne)
}

// applied looks at the record. A pending one is not done. When the bootstrap was applied, a section
// that changed since is noted once (serve) or is ErrChanged (the CLI), listing what changed.
func applied(ctx context.Context, d Deps, digest, section string, o Options) (Result, bool, error) {
	rec, err := d.Store.GetBootstrap(ctx)
	if errors.Is(err, store.ErrNotFound) || err == nil && rec.State == store.BootstrapPending {
		return Result{}, false, nil
	}
	if err != nil {
		return Result{}, true, err
	}
	res := Result{Already: true, Changed: rec.Digest != digest}
	if !res.Changed {
		return res, true, nil
	}
	if o.Actor.Kind == authz.ActorSystem {
		if rec.SeenDigest != digest {
			// it is not applied again: a credential row, a key or a grant stays as made (spec 0053 phase
			// 5c-6); a server's section names no tenant
			args := []any{"changed", changedFields(rec.Section, section)}
			if rec.Tenant != "" {
				args = append([]any{"tenant", rec.Tenant}, args...)
			}
			d.Log.Warn("bootstrap: the section changed after it was applied: it is not applied again; change what it made through the API "+
				"(or kista admin bootstrap -accept)", args...)
			if err := d.Store.SeeBootstrap(ctx, digest); err != nil {
				return res, true, err
			}
		}
		return res, true, nil
	}
	return res, true, fmt.Errorf("%w (applied %s by %s; changed: %s): change what it made through the API, or kista admin bootstrap -accept",
		ErrChanged, rec.AppliedAt.UTC().Format(time.RFC3339), rec.Actor, changedFields(rec.Section, section))
}

// changedFields names the top-level fields of the section that differ from the applied one.
func changedFields(old, cur string) string {
	var a, b map[string]json.RawMessage
	_ = json.Unmarshal([]byte(old), &a)
	_ = json.Unmarshal([]byte(cur), &b)
	keys := map[string]json.RawMessage{}
	maps.Copy(keys, a) // a member the section no longer has changed too
	maps.Copy(keys, b)
	var out []string
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		if string(a[k]) != string(b[k]) {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return "key versions only"
	}
	return strings.Join(out, ", ")
}

// lease takes the bootstrap lease; its context ends when a renewal fails, so a replica that lost
// the lease stops writing. When another replica holds it, lease waits for that replica's record
// (done) or for the lease to be free.
func lease(ctx context.Context, d Deps, o Options) (context.Context, func(), bool, error) {
	const ttl = time.Minute
	deadline := time.Now().Add(orDefault(o.Wait, 4*time.Minute))
	for {
		ok, err := d.Store.AcquireLease(ctx, store.BootstrapLease, o.Holder, ttl)
		if err != nil {
			return nil, nil, false, err
		}
		if ok {
			lctx, cancel := context.WithCancelCause(ctx)
			go func() {
				t := time.NewTicker(ttl / 3)
				defer t.Stop()
				for {
					select {
					case <-lctx.Done():
						return
					case <-t.C:
						if ok, err := d.Store.RenewLease(lctx, store.BootstrapLease, o.Holder, ttl); err != nil || !ok {
							cancel(fmt.Errorf("bootstrap: the lease was lost: %v", err))
							return
						}
					}
				}
			}()
			return lctx, func() {
				cancel(nil)
				_ = d.Store.ReleaseLease(context.WithoutCancel(ctx), store.BootstrapLease, o.Holder)
			}, false, nil
		}
		if rec, err := d.Store.GetBootstrap(ctx); err == nil && rec.State == store.BootstrapApplied {
			return nil, nil, true, nil
		}
		if time.Now().After(deadline) {
			return nil, nil, false, errors.New("bootstrap: another replica holds the lease; it did not finish in time")
		}
		select {
		case <-ctx.Done():
			return nil, nil, false, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// open opens and probes a channel key's signer reference for its purpose, answering its fingerprint.
func (d Deps) open(ctx context.Context, ref string) (string, error) {
	var sg signer.Signer
	var err error
	if po, ok := d.Keys.Signers.(keys.PurposeOpener); ok {
		sg, err = po.OpenPurpose(ctx, ref, keysource.PurposeChannel)
	} else {
		sg, err = d.Keys.Signers.Open(ctx, ref)
	}
	if err != nil {
		return "", fmt.Errorf("%w: %s: %w", keys.ErrSigner, ref, err)
	}
	if err := extfile.CheckKey(sg.Public()); err != nil {
		return "", fmt.Errorf("%w: %s: %w", store.ErrInvalid, ref, err)
	}
	if err := keys.Probe(ctx, sg); err != nil {
		return "", fmt.Errorf("%w: %s: %w", keys.ErrSigner, ref, err)
	}
	return extfile.Fingerprint(sg.Public()), nil
}

// Check compares every object the section names with what exists, writing nothing. Signers are
// opened and probed, and a new issuer's discovery document and JWKS are fetched.
func Check(ctx context.Context, d Deps, b config.Bootstrap, o Options) (Plan, error) {
	ctx = store.WithoutLimits(ctx) // spec 0038: planned as applied, past the tenant's limits
	var p Plan
	item := func(kind, name string, a Action, detail string, args ...any) {
		p.Items = append(p.Items, Item{Kind: kind, Name: name, Action: a, Detail: fmt.Sprintf(detail, args...)})
	}
	if rec, err := d.Store.GetBootstrap(ctx); err == nil && rec.State == store.BootstrapPending {
		if rec.Tenant != b.Tenant.Name {
			item("bootstrap", rec.Tenant, Refused, "a bootstrap of %s did not finish: kista admin bootstrap -rearm", sectionOf(rec.Tenant))
			return p, nil
		}
		p.Resumed = true
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return p, err
	}
	// versions: a C API per major, never changed
	have, err := d.Store.ListDuckDBVersions(ctx)
	if err != nil {
		return p, err
	}
	known := map[string]store.DuckDBVersion{}
	for _, v := range have {
		known[v.Name] = v
	}
	for _, v := range b.Versions {
		cur, ok := known[v.Version]
		if !ok {
			item("version", v.Version, Create, "")
			continue
		}
		if cur.Kind != v.Kind {
			item("version", v.Version, Refused, "it is %s, not %s", cur.Kind, v.Kind)
			continue
		}
		var missing, other []string
		for _, c := range v.CAPIs {
			i := slices.IndexFunc(cur.CAPIs, func(x store.CAPI) bool { return strings.HasPrefix(c, fmt.Sprintf("v%d.", x.Major)) })
			switch {
			case i < 0:
				missing = append(missing, c)
			case cur.CAPIs[i].String() != c:
				other = append(other, fmt.Sprintf("%s (it has %s)", c, cur.CAPIs[i]))
			}
		}
		switch {
		case len(other) > 0:
			item("version", v.Version, Refused, "C API %s", strings.Join(other, ", "))
		case len(missing) > 0:
			item("version", v.Version, Add, "C APIs %s", strings.Join(missing, ", "))
		default:
			item("version", v.Version, Same, "")
		}
	}
	// the tenant; a section without one is the server's, its versions, credential rows and upstreams
	// alone (spec 0051: the configuration refuses one naming a tenant's parts; spec 0053 phase 5c-5: an
	// upstream is the server's, named by no channel; phase 5c-6: its credential rows). It has no tenant
	// to adopt: what is absent is made, with -adopt or without
	b = b.Defaulted()
	tb := b.Tenant
	if tb.Name == "" {
		rows, err := checkCredentials(ctx, d, b, o, item)
		if err != nil {
			return p, err
		}
		return p, checkUpstreams(ctx, d, b, o, false, true, rows, item)
	}
	t, err := d.Store.GetTenantAny(ctx, tb.Name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		// spec 0051: the creation rules, the short-prefix holder's channels among them
		holder, herr := d.Store.ShortPrefixChannel(ctx, tb.Name)
		switch {
		case herr != nil:
			return p, herr
		case store.ValidNewName(tb.Name) != nil:
			item("tenant", tb.Name, Refused, "%v", store.ValidNewName(tb.Name))
		case holder != "":
			item("tenant", tb.Name, Refused, "the name is a channel of tenant %s, which holds the host's short prefixes: "+
				"<public_url>/%s is its channel for good", holder, tb.Name)
		default:
			// a single-tenant server's tenant is marked where it is made: refused while another row
			// holds the mark
			marked := ""
			if d.Tenants != nil && d.Tenants.DefaultTenant != "" {
				ts, err := d.Store.ListTenants(ctx)
				if err != nil {
					return p, err
				}
				for _, x := range ts {
					if !x.ShortPrefixAt.IsZero() && marked == "" {
						marked = x.Name
					}
				}
			}
			if marked != "" {
				item("tenant", tb.Name, Refused, "tenant %s holds the host's short prefixes", marked)
			} else {
				item("tenant", tb.Name, Create, "")
			}
		}
	case err != nil:
		return p, err
	default:
		p.TenantExists = true
		switch {
		case !t.DeletingAt.IsZero():
			item("tenant", tb.Name, Refused, "it is deleting or deleted: its name is kept for good")
		case t.State != store.TenantActive:
			item("tenant", tb.Name, Refused, "it is %s", t.State)
		case t.DisplayName != tb.DisplayName:
			item("tenant", tb.Name, Refused, "its display name differs (%q)", t.DisplayName)
		default:
			item("tenant", tb.Name, Same, "")
		}
	}
	tenantID := ""
	if p.TenantExists {
		tenantID = t.ID
	}
	// spec 0038: the tenant's own limits, those named (the configuration checked them): set with
	// the tenant, or those that differ changed
	if changed, err := limitsChanged(tb, t, p.TenantExists); err != nil {
		return p, err
	} else if len(changed) > 0 {
		act := Add
		if !p.TenantExists {
			act = Create
		}
		item("limits", tb.Name, act, "%s", limitsDetail(changed))
	} else if tb.Limits != nil {
		item("limits", tb.Name, Same, "")
	}
	for _, aud := range tb.Audiences {
		owner, err := d.Store.AudienceTenant(ctx, aud)
		switch {
		case err != nil:
			return p, err
		case owner == "":
			item("audience", aud, Create, "")
		case owner == tenantID:
			item("audience", aud, Same, "")
		default:
			item("audience", aud, Refused, "it is another tenant's")
		}
	}
	// the server's credential rows, then its upstreams, in the order the apply makes them (the
	// coordinator's review of 5c-6): before the channels. A tenant the bootstrap did not make, without
	// -adopt, is refused below whatever its upstreams are: the sources are not read then, so the
	// refusal is the answer, not a wait on the network
	rows, err := checkCredentials(ctx, d, b, o, item)
	if err != nil {
		return p, err
	}
	readSources := !p.TenantExists || p.Resumed || o.Adopt
	if err := checkUpstreams(ctx, d, b, o, p.TenantExists, readSources, rows, item); err != nil {
		return p, err
	}
	// channels, their versions and keys; a fingerprint once in the whole section
	fingerprints := map[string]string{}
	for _, cb := range b.Channels {
		var ch store.Channel
		exists := false
		if p.TenantExists {
			ch, err = d.Store.GetChannel(ctx, tb.Name, cb.Name)
			switch {
			case errors.Is(err, store.ErrNotFound):
			case err != nil:
				return p, err
			default:
				exists = true
			}
		}
		switch {
		case !exists:
			// spec 0051: the rules a channel is made by, checked before anything is applied (never at
			// a start that finds it made)
			if why, err := d.newChannelRefusal(ctx, tb.Name, cb.Name); err != nil {
				return p, err
			} else if why != "" {
				item("channel", cb.Name, Refused, "%s", why)
			} else {
				item("channel", cb.Name, Create, "")
			}
		case ch.Kind != cb.Kind:
			item("channel", cb.Name, Refused, "it is %s, not %s", ch.Kind, cb.Kind)
		default:
			item("channel", cb.Name, Same, "")
		}
		var serves []string
		if exists {
			if serves, err = d.Store.ChannelVersions(ctx, ch.ID); err != nil {
				return p, err
			}
		}
		var add []string
		for _, v := range cb.Versions {
			if _, ok := known[v]; !ok && !slices.ContainsFunc(b.Versions, func(x config.BootstrapVersion) bool { return x.Version == v }) {
				item("versions", cb.Name, Refused, "DuckDB version %s is neither known nor in versions", v)
				continue
			}
			if !slices.Contains(serves, v) {
				add = append(add, v)
			}
		}
		if len(add) > 0 {
			item("versions", cb.Name, Add, "%s", strings.Join(add, ", "))
		}
		if cb.Key == "" {
			continue
		}
		fp, err := d.open(ctx, cb.Key)
		if err != nil {
			return p, err
		}
		if other, dup := fingerprints[fp]; dup {
			item("key", cb.Name, Refused, "%s is %s's key too", fp, other)
			continue
		}
		fingerprints[fp] = "channel " + cb.Name
		var chKeys []store.Key
		if exists {
			if chKeys, err = d.Store.ListKeys(ctx, ch.ID); err != nil {
				return p, err
			}
		}
		owner, err := d.Store.FingerprintKey(ctx, fp)
		if err != nil {
			return p, err
		}
		switch {
		case owner != "" && slices.ContainsFunc(chKeys, func(x store.Key) bool { return x.ID == owner && x.State == store.KeyActive }):
			item("key", cb.Name, Same, "%s", fp)
		case owner == store.ClientKeyMark: // spec 0053 phase 5b-4: what Keys.Add refuses, said before any write
			item("key", cb.Name, Refused, "%s is a client key (upstreams.client_key, now or before)", fp)
		case owner != "":
			item("key", cb.Name, Refused, "%s is another key's, or not this channel's active one", fp)
		case len(chKeys) > 0:
			item("key", cb.Name, Refused, "the channel has keys, none of them this one active")
		default:
			item("key", cb.Name, Create, "%s", fp)
		}
	}
	// the issuer, its console client, grants
	var ta store.TenantAuth
	if p.TenantExists {
		if ta, err = d.Store.GetTenantAuth(ctx, tenantID); err != nil {
			return p, err
		}
	}
	if ib := b.Issuer; ib != nil {
		want, err := ib.IssuerRecord()
		if err == nil {
			err = auth.CheckIssuer(&want, d.Auth.AllowHTTP)
		}
		if err != nil {
			return p, fmt.Errorf("%w: %w", store.ErrInvalid, err)
		}
		var cur *store.Issuer
		for i := range ta.Issuers {
			switch is := &ta.Issuers[i]; {
			case is.Name == ib.Name:
				cur = is
			case strings.TrimRight(is.URL, "/") == strings.TrimRight(ib.URL, "/"):
				item("issuer", ib.Name, Refused, "the tenant's issuer %s has its URL", is.Name)
			}
		}
		switch {
		case cur == nil:
			// fetched now, as issuer add fetches them: an issuer not reachable yet is found before
			// any write; a host off egress.hosts (a discovered jwks_uri's) is refused, never retried
			jwks, err := d.Auth.IssuerJWKS(ctx, tb.Name, want)
			if errors.Is(err, egress.ErrHostNotAllowed) {
				item("issuer", ib.Name, Refused, "%v", err)
				break
			} else if err != nil {
				return p, err
			}
			if n, err := auth.CheckJWKS(ctx, d.Auth.Fetch, jwks); err != nil || n == 0 {
				return p, fmt.Errorf("%w: the JWKS of %s: %v (%d keys)", tenants.ErrIssuerFetch, want.URL, err, n)
			}
			item("issuer", ib.Name, Create, "")
		case issuerDiff(*cur, want) != "":
			item("issuer", ib.Name, Refused, "its %s differs", issuerDiff(*cur, want))
		default:
			item("issuer", ib.Name, Same, "")
		}
		if cc := ib.Console; cc != nil {
			var have *store.ConsoleClient
			if cur != nil {
				iss, ccs, err := d.Store.ConsoleClients(ctx, tenantID)
				if err != nil {
					return p, err
				}
				for i := range iss {
					if iss[i].ID == cur.ID {
						have = &ccs[i]
					}
				}
			}
			switch {
			case have == nil:
				item("console", ib.Name, Create, "%s", cc.ClientID)
			case have.ClientID != cc.ClientID || have.Audience != cc.Audience || have.AudienceParameter != cc.AudienceParameter ||
				!slices.Equal(have.Scopes, cc.ScopeList()):
				item("console", ib.Name, Refused, "another console client is set (%s)", have.ClientID)
			default:
				item("console", ib.Name, Same, "%s", cc.ClientID)
			}
		}
	}
	for _, g := range b.Grants {
		if hasGrant(ta, g) {
			item("grant", g.Key(), Same, "")
		} else {
			item("grant", g.Key(), Create, "")
		}
	}
	var tn *store.Tenant
	if p.TenantExists {
		tn = &t
	}
	if err := checkKeys(ctx, d, b, tn, item); err != nil {
		return p, err
	}
	if err := checkTakes(ctx, d, b, p.TenantExists, item); err != nil {
		return p, err
	}
	// adoption: nothing is made in a tenant the bootstrap did not make, unless asked
	if p.TenantExists && !p.Resumed && p.tenantChanges() && !o.Adopt {
		item("tenant", tb.Name, Refused, "it exists and the bootstrap would change it: kista admin bootstrap -adopt")
	}
	return p, nil
}

// newChannelRefusal is why a section's channel may not be made in tenant (spec 0051), "" when it may:
// a name a later route at the root may take; on a single-tenant server, a tenant's name (a deleted
// tenant's too, and the section's own tenant's, made in the same run), whose short address would be
// that tenant's long one.
func (d Deps) newChannelRefusal(ctx context.Context, tenant, channel string) (string, error) {
	if err := store.ValidNewName(channel); err != nil {
		return err.Error(), nil
	}
	if d.Tenants == nil || d.Tenants.DefaultTenant == "" {
		return "", nil
	}
	held := channel == tenant
	if !held {
		_, err := d.Store.GetTenantAny(ctx, channel)
		switch {
		case err == nil:
			held = true
		case !errors.Is(err, store.ErrNotFound):
			return "", err
		}
	}
	if held {
		return "the name is a tenant's: on a single-tenant server https://<host>/" + channel + "/… is that tenant's address", nil
	}
	return "", nil
}

// sectionOf names a section by its tenant: the server's when it has none (spec 0051).
func sectionOf(tenant string) string {
	if tenant == "" {
		return "the server's section"
	}
	return "tenant " + tenant
}

// subjectOf is a bootstrap event's subject: its tenant, or the server for a section without one
// (spec 0051).
func subjectOf(tenant string) string {
	if tenant == "" {
		return "server"
	}
	return "tenant:" + tenant
}

// issuerDiff names the first field the existing issuer has otherwise than the section's (checked,
// so defaulted as issuer add defaults it).
func issuerDiff(cur, want store.Issuer) string {
	switch {
	case strings.TrimRight(cur.URL, "/") != strings.TrimRight(want.URL, "/"):
		return "url"
	case cur.JWKSURI != want.JWKSURI:
		return "jwks_uri"
	case !slices.Equal(cur.Algorithms, want.Algorithms):
		return "algorithms"
	case !maps.Equal(cur.RequiredClaims, want.RequiredClaims) && (len(want.RequiredClaims) > 0 || len(cur.RequiredClaims) > 0):
		return "required_claims"
	case !slices.Equal(cur.RolesClaim, want.RolesClaim):
		return "roles_claim"
	case !slices.Equal(cur.GroupsClaim, want.GroupsClaim):
		return "groups_claim"
	case !slices.Equal(cur.ClientClaim, want.ClientClaim):
		return "client_claim"
	case cur.MaxTokenLifetime != want.MaxTokenLifetime:
		return "max_lifetime"
	}
	return ""
}

// hasGrant reports whether the tenant holds the grant: its principal, verbs and scope. A grant on a
// channel without an extension, of the channel's type, is the same as one of every type there (spec
// 0034: the store holds it so).
func hasGrant(ta store.TenantAuth, g config.BootstrapGrant) bool {
	for _, x := range ta.Grants {
		y := config.BootstrapGrant{Principal: x.Principal(), Verbs: x.Verbs, Channel: x.ChannelName, Extension: x.Package, PackageType: x.TypeShown()}
		want := g
		if want.Channel != "" && want.Extension == "" && want.Channel == x.ChannelName && want.PackageType == x.ChannelType {
			want.PackageType = ""
		}
		if x.PackageGroupID == "" && y.Key() == want.Key() {
			return true
		}
	}
	return false
}

// apply checks, then records the bootstrap pending, makes what the plan creates and records it
// applied. A refusal writes nothing.
func apply(ctx context.Context, d Deps, b config.Bootstrap, digest, section string, o Options) (Result, error) {
	ctx = store.WithoutLimits(ctx) // spec 0038: what the bootstrap makes meets only the ceilings
	p, err := Check(ctx, d, b, o)
	res := Result{Plan: p}
	if err != nil {
		return res, err
	}
	if r := p.Refusals(); len(r) > 0 {
		lines := make([]string, len(r))
		for i, x := range r {
			lines[i] = x.String()
		}
		return res, fmt.Errorf("%w: %s", ErrRefused, strings.Join(lines, "; "))
	}
	a := o.Actor
	b = b.Defaulted()
	tb := b.Tenant
	// pending before the first write: a run after a failure goes on with the tenant it made
	if !p.Resumed && p.Changes() {
		rec := store.Bootstrap{Tenant: tb.Name, Digest: digest, SeenDigest: digest, Section: section, Actor: a.String()}
		if err := d.Store.InsertBootstrap(ctx, &rec); err != nil {
			return res, err
		}
	}
	created := map[string][]string{}
	made := func(kind, name string) { created[kind] = append(created[kind], name) }
	for _, v := range b.Versions {
		switch p.action("version", v.Version) {
		case Create:
			if _, err := d.Tenants.AddVersion(ctx, a, v.Version, v.Kind, v.CAPIs); err != nil {
				return res, err
			}
			made("version", v.Version)
		case Add:
			cur, err := d.Store.ListDuckDBVersions(ctx)
			if err != nil {
				return res, err
			}
			for _, c := range v.CAPIs {
				if !slices.ContainsFunc(cur, func(x store.DuckDBVersion) bool {
					return x.Name == v.Version && slices.ContainsFunc(x.CAPIs, func(y store.CAPI) bool { return y.String() == c })
				}) {
					if _, err := d.Tenants.AddVersionCAPI(ctx, a, v.Version, c); err != nil {
						return res, err
					}
					made("c_api", v.Version+" "+c)
				}
			}
		}
	}
	var limits map[string]int64
	if p.action("limits", tb.Name) != Same && tb.Limits != nil {
		if limits, err = tb.Limits.Named(store.CurrentCeilings()); err != nil {
			return res, err
		}
	}
	if p.action("tenant", tb.Name) == Create {
		// spec 0038: with its limits, in the creating transaction
		if _, err := d.Tenants.CreateTenantWithLimits(ctx, a, tb.Name, tb.DisplayName, limits); err != nil {
			return res, err
		}
		made("tenant", tb.Name)
		if len(limits) > 0 {
			made("limits", tb.Name+" "+limitsDetail(limits))
		}
	} else if p.action("limits", tb.Name) == Add {
		t, err := d.Store.GetTenant(ctx, tb.Name)
		if err != nil {
			return res, err
		}
		changed, err := limitsChanged(tb, t, true)
		if err != nil {
			return res, err
		}
		if _, _, err := d.Tenants.SetTenantLimits(ctx, a, tb.Name, changed, ""); err != nil {
			return res, err
		}
		made("limits", tb.Name+" "+limitsDetail(changed))
	}
	for _, aud := range tb.Audiences {
		if p.action("audience", aud) == Create {
			if err := d.Auth.AddAudience(ctx, a, tb.Name, aud); err != nil {
				return res, err
			}
			made("audience", aud)
		}
	}
	// the server's credential rows (spec 0053 phase 5c-6), before the upstreams that may name them
	for _, cb := range b.Credentials {
		if p.action("credential", cb.Name) == Create {
			if _, err := d.Credentials.Add(ctx, a, cb.Spec()); err != nil {
				return res, err
			}
			made("credential", cb.Name)
		}
	}
	// the server's upstreams (spec 0024; spec 0053 phase 5c-5: named by no channel), before the
	// channels, so a passthrough channel is made following its upstream: each due for a first run
	for _, ub := range b.Upstreams {
		if p.action("upstream", ub.Name) == Create {
			if _, err := d.Upstreams.Add(ctx, a, upstreamSpec(ub)); err != nil {
				return res, err
			}
			made("upstream", ub.Name)
		}
	}
	for _, cb := range b.Channels {
		pass := passthroughKey(cb)
		switch newChannel := p.action("channel", cb.Name) == Create; {
		case newChannel && p.action("passthrough", pass) == Create:
			if _, err := d.Tenants.CreatePassthrough(ctx, a, tb.Name, cb.Name, cb.Upstream); err != nil {
				return res, err
			}
			made("channel", cb.Name)
			made("passthrough", pass)
		case newChannel:
			if _, err := d.Tenants.CreateChannel(ctx, a, tb.Name, cb.Name, cb.Kind, ""); err != nil { // the default type
				return res, err
			}
			made("channel", cb.Name)
		case p.action("passthrough", pass) == Create: // a passthrough channel that exists without a follow
			if _, err := d.Releases.SetFollow(ctx, a, tb.Name, cb.Name, store.SourceUpstreamPrefix+cb.Upstream, ""); err != nil {
				return res, err
			}
			made("passthrough", pass)
		}
		if p.action("versions", cb.Name) == Add {
			ch, err := d.Store.GetChannel(ctx, tb.Name, cb.Name)
			if err != nil {
				return res, err
			}
			serves, err := d.Store.ChannelVersions(ctx, ch.ID)
			if err != nil {
				return res, err
			}
			var add []string
			for _, v := range cb.Versions {
				if !slices.Contains(serves, v) {
					add = append(add, v)
				}
			}
			if len(add) > 0 {
				if _, err := d.Tenants.SetChannelVersions(ctx, a, tb.Name, cb.Name, add, nil); err != nil {
					return res, err
				}
				made("channel versions", cb.Name+" "+strings.Join(add, ","))
			}
		}
		if cb.Key != "" && p.action("key", cb.Name) == Create {
			if _, err := d.Keys.Add(ctx, a, tb.Name, cb.Name, cb.Key, true); err != nil {
				return res, err
			}
			made("key", cb.Name)
		}
	}
	if ib := b.Issuer; ib != nil {
		if p.action("issuer", ib.Name) == Create {
			is, err := ib.IssuerRecord()
			if err != nil {
				return res, err
			}
			if _, err := d.Auth.AddIssuer(ctx, a, tb.Name, is); err != nil {
				return res, err
			}
			made("issuer", ib.Name)
		}
		if cc := ib.Console; cc != nil && p.action("console", ib.Name) == Create {
			c := store.ConsoleClient{ClientID: cc.ClientID, Scopes: cc.ScopeList(), Audience: cc.Audience, AudienceParameter: cc.AudienceParameter}
			if _, err := d.Auth.SetConsoleClient(ctx, a, tb.Name, ib.Name, "", c); err != nil {
				return res, err
			}
			made("console", ib.Name)
		}
	}
	for _, g := range b.Grants {
		if p.action("grant", g.Key()) == Create {
			on := tenants.GrantOn{Channel: g.Channel, Package: g.Extension, PackageType: g.PackageType}
			if _, err := d.Auth.AddGrant(ctx, a, tb.Name, g.Principal, g.Verbs, on); err != nil {
				return res, err
			}
			made("grant", g.Key())
		}
	}
	// the tenant's publisher keys (spec 0053 phase 5c-6), whatever publishers.tenant_keys says: the
	// bootstrap acts as the server, no tenant principal; an expiry counted from now
	for _, kb := range b.PublisherKeys {
		pk, err := auth.ParsePublicKey(kb.PublicKey)
		if err != nil || p.action("publisher-key", pk.Fingerprint) != Create {
			continue // the plan refused what does not parse
		}
		life, err := kb.LifetimeDuration()
		if err != nil {
			return res, err
		}
		var expires time.Time
		if life > 0 {
			expires = d.Store.Now().Add(life)
		}
		if _, err := d.Auth.AddPublisherKey(ctx, a, tb.Name, kb.PublicKey, expires); err != nil {
			return res, err
		}
		made("publisher-key", pk.Fingerprint)
	}
	// what the channels take (spec 0053 phase 5c-5): every hold first, so a rule's or a follow's first
	// automatic placement waits for its channel's delay; then the rules, so the placement pass never
	// lets a follow take a name a section's rule gives another source; then the follows (the
	// coordinator's review of 5c-5)
	for _, cb := range b.Channels {
		if p.action("hold", cb.Name) == Create {
			hold, err := cb.HoldDuration()
			if err != nil {
				return res, err
			}
			if _, err := d.Releases.SetChannelHold(ctx, a, tb.Name, cb.Name, hold); err != nil {
				return res, err
			}
			made("hold", cb.Name+" "+hold.String())
		}
	}
	for _, cb := range b.Channels {
		for _, r := range cb.Rules {
			if k := takeKey(cb.Name, r.Name); p.action("rule", k) == Create {
				if _, err := d.Releases.SetSource(ctx, a, tb.Name, cb.Name, r.Name, r.Source, r.Mode); err != nil {
					return res, err
				}
				made("rule", k)
			}
		}
	}
	for _, cb := range b.Channels {
		for _, f := range cb.Follows {
			if k := takeKey(cb.Name, f.Source); p.action("follow", k) == Create {
				if _, err := d.Releases.SetFollow(ctx, a, tb.Name, cb.Name, f.Source, f.Mode); err != nil {
					return res, err
				}
				made("follow", k)
			}
		}
	}
	var t store.Tenant // none for the server's section (spec 0051): its events are the server's
	if tb.Name != "" {
		if t, err = d.Store.GetTenant(ctx, tb.Name); err != nil {
			return res, err
		}
	}
	rec := store.Bootstrap{Tenant: tb.Name, Digest: digest, SeenDigest: digest, Section: section, Actor: a.String()}
	err = d.Store.InTx(ctx, "", func(tx *store.Tx) error {
		if !p.Resumed && !p.Changes() {
			// everything was there already: recorded with nothing made
			if err := tx.InsertPendingBootstrap(ctx, &rec); err != nil {
				return err
			}
		}
		if err := tx.ApplyBootstrap(ctx, &rec); err != nil {
			return err
		}
		return tx.Event(ctx, t.ID, a.String(), "bootstrap.apply", subjectOf(tb.Name), map[string]any{"tenant": tb.Name,
			"digest": digest, "source": o.Source, "version": o.Version, "host": o.Host, "created": created})
	})
	if errors.Is(err, store.ErrExists) {
		res.Already = true
		return res, nil
	}
	if err != nil {
		return res, err
	}
	res.Applied = true
	return res, nil
}

// Accept takes a changed section as the applied one, without applying it (kista admin bootstrap
// -accept).
func Accept(ctx context.Context, d Deps, b config.Bootstrap, a authz.Actor) error {
	digest, section, err := Digest(b)
	if err != nil {
		return err
	}
	rec, err := d.Store.GetBootstrap(ctx)
	if err != nil {
		return err
	}
	if rec.State != store.BootstrapApplied {
		return fmt.Errorf("%w: the bootstrap did not finish: nothing to accept", store.ErrConflict)
	}
	return d.Store.InTx(ctx, "", func(tx *store.Tx) error {
		if err := tx.AcceptBootstrap(ctx, digest, section); err != nil {
			return err
		}
		return tx.Event(ctx, tenantID(ctx, d, rec.Tenant), a.String(), "bootstrap.accept", subjectOf(rec.Tenant),
			map[string]any{"tenant": rec.Tenant, "digest": digest, "previous": rec.Digest})
	})
}

// Rearm deletes the record, so the next apply checks the section again (kista admin bootstrap
// -rearm): with -adopt, it makes what is absent.
func Rearm(ctx context.Context, d Deps, a authz.Actor) error {
	rec, err := d.Store.GetBootstrap(ctx)
	if err != nil {
		return err
	}
	return d.Store.InTx(ctx, "", func(tx *store.Tx) error {
		if _, err := tx.DeleteBootstrap(ctx); err != nil {
			return err
		}
		return tx.Event(ctx, tenantID(ctx, d, rec.Tenant), a.String(), "bootstrap.rearm", subjectOf(rec.Tenant),
			map[string]any{"tenant": rec.Tenant, "digest": rec.Digest})
	})
}

// tenantID is a tenant's id for an event; "" (the server's) when it is gone or there is none.
func tenantID(ctx context.Context, d Deps, name string) string {
	if name == "" {
		return ""
	}
	t, err := d.Store.GetTenant(ctx, name)
	if err != nil {
		return ""
	}
	return t.ID
}

// itemFunc adds an item to the plan.
type itemFunc func(kind, name string, a Action, detail string, args ...any)

// takeKey names what a channel takes in a plan: "<channel> <source>" (a follow, a passthrough
// channel's upstream), "<channel> <name>" (a rule).
func takeKey(channel, what string) string {
	return channel + " " + what
}

// passthroughKey names a passthrough channel's upstream in a plan: "<channel> upstream:<name>".
func passthroughKey(cb config.BootstrapChannel) string {
	return takeKey(cb.Name, store.SourceUpstreamPrefix+cb.Upstream)
}

// followRefusal is why a channel (its kind, package type and number of follows) may not follow an
// upstream that exists, as release.Service.SetFollow refuses it ("": it may): a signed channel of
// another package type; a passthrough channel with a follow already, or an upstream that is not a
// passthrough channel's (store.PassthroughUpstream); a channel of another kind.
func followRefusal(kind, packageType string, follows int, u store.Upstream) string {
	switch kind {
	case store.ChannelSigned:
		if packageType != pkgtype.DuckDBExtension {
			return fmt.Sprintf("the channel serves %s, an upstream brings %s", packageType, pkgtype.DuckDBExtension)
		}
	case store.ChannelPassthrough:
		if follows > 0 {
			return "a passthrough channel has exactly one follow, of its duckdb-core upstream"
		}
		if err := store.PassthroughUpstream(u); err != nil {
			return err.Error()
		}
	default:
		return "a " + kind + " channel follows nothing"
	}
	return ""
}

// upstreamSpec is a section's upstream as upstream add takes it (spec 0053 phase 4d: an upstream has
// no home channel; phase 5c-5: the channels that take it name it).
func upstreamSpec(u config.BootstrapUpstream) upstream.Spec {
	return upstream.Spec{Name: u.Name, Kind: u.Kind, Prefix: u.Prefix, Mode: u.Mode,
		Visibility: u.Visibility, Credential: u.Credential, FetchMode: u.Fetch, Keys: u.Keys, Platforms: u.Platforms, Entries: u.StoreEntries(),
		DuckDBVersions: u.DuckDBVersions}
}

// checkUpstreams plans the section's upstreams, the server's (spec 0024; spec 0053 phase 5c-5: named
// by no channel, the channels that take them planned by checkTakes): one of the name the server holds
// is reused when its spec is the section's, and refused otherwise. An absent one is checked as
// upstream add checks it, its source's .well-known read, all of them together, as if those before
// were added (CheckAddAll), so a refusal is found before any write. A source not reachable for now
// is upstream.ErrSourceFetch, which the bootstrap tries again. rows are the credential rows the
// section makes first (spec 0053 phase 5c-6): an upstream naming one is checked without it, since it
// does not exist yet; the configuration checked it (its prefix and allow_public, as a file entry's),
// and Add checks it again once it is made.
func checkUpstreams(ctx context.Context, d Deps, b config.Bootstrap, o Options, tenantExists, readSources bool, rows map[string]bool,
	item itemFunc) error {
	if len(b.Upstreams) == 0 {
		return nil
	}
	if tenantExists {
		t, err := d.Store.GetTenantAny(ctx, b.Tenant.Name)
		if err != nil {
			return err
		}
		if t.State != store.TenantActive || !t.DeletingAt.IsZero() {
			return nil // the tenant itself is refused: nothing more to check in it
		}
	}
	spec := func(ub config.BootstrapUpstream) upstream.Spec {
		sp := upstreamSpec(ub)
		if rows[ub.Credential] {
			sp.Credential = ""
		}
		return sp
	}
	var absent []config.BootstrapUpstream
	making := 0 // the upstreams the section would make: every absent one (the coordinator's review of 5b-6)
	for _, ub := range b.Upstreams {
		cur, err := serverUpstream(ctx, d, ub.Name)
		if err != nil {
			return err
		}
		if cur != nil {
			if why := upstreamDiff(*cur, ub); why != "" {
				item("upstream", ub.Name, Refused, "its %s differs: an upstream of the name exists on the server", why)
				continue
			}
			item("upstream", ub.Name, Same, "")
			continue
		}
		// spec 0053 phase 4b: its own matrix's DuckDB versions, registered by the section or on the
		// server, a development build's for a repository upstream only
		// sectionOnly: a version the section registers in this run, which the server has not yet: the
		// upstream is checked by itself (CheckSource), not by CheckAddAll's trial insert, which reads the
		// server's versions
		unknown, dev, sectionOnly := "", "", false
		for _, v := range ub.DuckDBVersions {
			kind := ""
			if i := slices.IndexFunc(b.Versions, func(x config.BootstrapVersion) bool { return x.Version == v }); i >= 0 {
				kind = b.Versions[i].Kind
				if on, err := d.Store.DuckDBVersionKind(ctx, v); err != nil {
					return err
				} else if on == "" {
					sectionOnly = true
				}
			} else {
				var err error
				if kind, err = d.Store.DuckDBVersionKind(ctx, v); err != nil {
					return err
				}
			}
			switch {
			case kind == "" && unknown == "":
				unknown = v
			case kind == "dev" && ub.Kind != store.UpstreamRepo && dev == "":
				dev = v
			}
		}
		if unknown != "" {
			item("upstream", ub.Name, Refused, "its duckdb_versions name %s, registered neither by the section nor on the server", unknown)
			continue
		}
		if dev != "" {
			item("upstream", ub.Name, Refused, "its duckdb_versions name %s, a development build: DuckDB's repositories publish nothing for one", dev)
			continue
		}
		making++
		if !readSources {
			item("upstream", ub.Name, Create, "%s (not checked: the tenant needs -adopt)", ub.Kind)
			continue
		}
		if sectionOnly {
			_, err := d.Upstreams.CheckSource(ctx, spec(ub))
			if cerr := classify(err, ub, item); cerr != nil {
				return cerr
			}
			continue
		}
		absent = append(absent, ub)
	}
	// the server's count with every one the section makes (spec 0053 phase 5b-6, P23:
	// limits.ceilings.upstreams; the apply's adds take the add lock, which holds it then)
	if making > 0 {
		have := 0
		if err := d.Store.InTx(ctx, "", func(tx *store.Tx) error {
			all, err := tx.ListUpstreams(ctx)
			have = len(all)
			return err
		}); err != nil {
			return err
		}
		if have+making > store.MaxUpstreams {
			item("upstream", "*", Refused, "the server would hold %d upstreams (at most %d)", have+making, store.MaxUpstreams)
		}
	}
	// the absent upstreams: checked together, each as if those before it were added, so two of the
	// section's never pass alone and collide in the apply
	for len(absent) > 0 {
		sps := make([]upstream.Spec, len(absent))
		for i, ub := range absent {
			sps[i] = spec(ub)
		}
		i, err := d.Upstreams.CheckAddAll(ctx, o.Actor, sps)
		if err == nil {
			for _, ub := range absent {
				if err := classify(nil, ub, item); err != nil {
					return err
				}
			}
			break
		}
		if err := classify(err, absent[i], item); err != nil {
			return err
		}
		absent = slices.Delete(absent, i, i+1)
	}
	return nil
}

// checkCredentials plans the server's credential rows (spec 0053 phase 5c-6), made before the
// upstreams: a row of the name with the section's members is Same, one that differs is Refused (the
// bootstrap never changes a row: the API and the console do); an absent one is checked as credential
// add checks it (CheckAdd: its members, a name no file entry has, the client key, egress.hosts),
// refused while an upstream names its name already (a row adopts no upstream, spec 0053 phase 5b-4),
// and Create. Every row the section would make counts against limits.ceilings.credentials with the
// server's. It answers the rows the apply makes.
func checkCredentials(ctx context.Context, d Deps, b config.Bootstrap, o Options, item itemFunc) (map[string]bool, error) {
	if len(b.Credentials) == 0 {
		return nil, nil
	}
	if d.Credentials == nil {
		return nil, errors.New("bootstrap: the section's credential rows need the credential service")
	}
	rows := map[string]bool{}
	for _, cb := range b.Credentials {
		sp := cb.Spec()
		cur, err := d.Store.GetCredential(ctx, cb.Name)
		switch {
		case err == nil:
			if why := credentialDiff(cur, sp); why != "" {
				item("credential", cb.Name, Refused, "its %s differs: a credential row of the name exists on the server", why)
			} else {
				item("credential", cb.Name, Same, "")
			}
			continue
		case !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
		if err := d.Credentials.CheckAdd(ctx, o.Actor, sp); err != nil {
			switch {
			case errors.Is(err, store.ErrInvalid), errors.Is(err, credential.ErrFileEntry), errors.Is(err, egress.ErrHostNotAllowed):
				item("credential", cb.Name, Refused, "%v", err)
				continue
			}
			return nil, err
		}
		var by []store.CredentialUse
		if err := d.Store.InTx(ctx, "", func(tx *store.Tx) error {
			var err error
			by, err = tx.UpstreamsNaming(ctx, cb.Name)
			return err
		}); err != nil {
			return nil, err
		}
		if len(by) > 0 {
			ups := make([]string, len(by))
			for i, u := range by {
				ups[i] = u.Upstream
			}
			item("credential", cb.Name, Refused, "the upstreams %s name it already: clear their credential first", strings.Join(ups, ", "))
			continue
		}
		item("credential", cb.Name, Create, "%s", sp.Prefix)
		rows[cb.Name] = true
	}
	if len(rows) > 0 {
		have, err := d.Store.Credentials(ctx)
		if err != nil {
			return nil, err
		}
		if len(have)+len(rows) > store.MaxCredentials {
			item("credential", "*", Refused, "the server would hold %d credential rows (at most %d)", len(have)+len(rows), store.MaxCredentials)
		}
	}
	return rows, nil
}

// credentialDiff names the first member a credential row has otherwise than the section's ("" when
// it is the same).
func credentialDiff(cur store.Credential, want credspec.Spec) string {
	switch {
	case cur.Prefix != want.Prefix:
		return "prefix"
	case cur.TokenURL != want.TokenURL:
		return "token_url"
	case cur.ClientID != want.ClientID:
		return "client_id"
	case cur.Scope != want.Scope:
		return "scope"
	case cur.Audience != want.Audience:
		return "audience"
	case cur.AllowPublic != want.AllowPublic:
		return "allow_public"
	}
	return ""
}

// checkKeys plans the tenant's publisher keys (spec 0053 phase 5c-6), by fingerprint: one the tenant
// holds is Same, expired too (not renewed: the section rotates it with a new key; an expired key
// never blocks an apply); an absent one Create, with a lifetime within
// limits.ceilings.publisher_key_lifetime in force, unless the tenant removed it as stolen
// (take_back_since) and has not added it again since, which is Refused: a stolen key is never added
// again, as long as the removal's event is kept (events.retention: the per-tenant row cap keeps it).
// Every key the section would make counts against
// limits.ceilings.publisher_keys with the tenant's, as AddPublisherKey counts them (the
// coordinator's review of 5c-6). tenant is nil when it is made by the apply.
func checkKeys(ctx context.Context, d Deps, b config.Bootstrap, tenant *store.Tenant, item itemFunc) error {
	if len(b.PublisherKeys) == 0 {
		return nil
	}
	var have []store.PublisherKey
	if tenant != nil {
		if tenant.State != store.TenantActive || !tenant.DeletingAt.IsZero() {
			return nil // the tenant itself is refused: nothing more to check in it
		}
		var err error
		if have, err = d.Store.PublisherKeys(ctx, tenant.ID); err != nil {
			return err
		}
	}
	now := d.Store.Now()
	expired := func(k store.PublisherKey) bool { return !k.ExpiresAt.IsZero() && !k.ExpiresAt.After(now) }
	var removed map[string]keyRemoval // read once, when a key is absent from a tenant that exists
	making := 0
	for i, kb := range b.PublisherKeys {
		pk, err := auth.ParsePublicKey(kb.PublicKey)
		if err != nil {
			item("publisher-key", fmt.Sprintf("publisher_keys[%d]", i), Refused, "%v", err)
			continue
		}
		life, err := kb.LifetimeDuration()
		j := slices.IndexFunc(have, func(k store.PublisherKey) bool { return k.Fingerprint == pk.Fingerprint })
		if err == nil && j < 0 && tenant != nil && removed == nil {
			if removed, err = keyRemovals(ctx, d, tenant.ID); err != nil {
				return err
			}
		}
		r := removed[pk.Fingerprint]
		switch {
		case err != nil:
			item("publisher-key", pk.Fingerprint, Refused, "%v", err)
		case j >= 0 && expired(have[j]):
			item("publisher-key", pk.Fingerprint, Same, "expired %s: not renewed; rotate it (a new key in the section)",
				have[j].ExpiresAt.UTC().Format(time.RFC3339))
		case j >= 0:
			item("publisher-key", pk.Fingerprint, Same, "%s", pk.Title)
		case !r.stolen.IsZero():
			item("publisher-key", pk.Fingerprint, Refused, "removed as stolen at %s: take it out of the section",
				r.stolen.UTC().Format(time.RFC3339))
		case life > store.MaxKeyLifetime:
			item("publisher-key", pk.Fingerprint, Refused, "a key expires within %s (limits.ceilings.publisher_key_lifetime), or never",
				store.MaxKeyLifetime)
		default:
			making++
			lasts := "never expires"
			if life > 0 {
				lasts = "a lifetime of " + life.String() + " from the apply"
			}
			if !r.at.IsZero() {
				item("publisher-key", pk.Fingerprint, Create, "removed %s by %s; added again, %s", r.at.UTC().Format(time.RFC3339), r.actor, lasts)
			} else {
				item("publisher-key", pk.Fingerprint, Create, "%s, %s", pk.Title, lasts)
			}
		}
	}
	unexpired := 0
	for _, k := range have {
		if !expired(k) {
			unexpired++
		}
	}
	switch {
	case making == 0:
	case unexpired+making > store.MaxPublisherKeys:
		item("publisher-key", "*", Refused, "the tenant would hold %d unexpired publisher keys (at most %d)", unexpired+making,
			store.MaxPublisherKeys)
	case len(have)+making > 2*store.MaxPublisherKeys:
		item("publisher-key", "*", Refused, "the tenant would hold %d publisher keys, expired ones included (at most %d)", len(have)+making,
			2*store.MaxPublisherKeys)
	}
	return nil
}

// keyRemoval is what the tenant's events say of a publisher key's removals: the latest one (its time
// and actor), and the latest removed as stolen (take_back_since) with no addition since, zero for
// none.
type keyRemoval struct {
	at, stolen time.Time
	actor      string
	added      bool // an addition newer than the events read so far: an older stolen mark is cleared
}

// keyRemovals reads a tenant's publisher.key.add and publisher.key.remove events, by fingerprint,
// newest first, page by page: as far back as events.retention keeps them. A key added again after
// its removal as stolen (an administrator's deliberate act) is no longer marked stolen (the
// coordinator's post-PR review of 5c-6).
func keyRemovals(ctx context.Context, d Deps, tenantID string) (map[string]keyRemoval, error) {
	const page = 500
	out := map[string]keyRemoval{}
	f := store.EventFilter{Kinds: []string{"publisher.key.add", "publisher.key.remove"}, Limit: page}
	for {
		evs, err := d.Store.ListEvents(ctx, tenantID, f)
		if err != nil {
			return nil, err
		}
		for _, e := range evs {
			var data struct {
				Fingerprint   string `json:"fingerprint"`
				TakeBackSince string `json:"take_back_since"`
			}
			if json.Unmarshal([]byte(e.Data), &data) != nil || data.Fingerprint == "" {
				continue
			}
			r := out[data.Fingerprint]
			switch {
			case e.Kind == "publisher.key.add":
				r.added = true
			case r.at.IsZero():
				r.at, r.actor = e.At, e.Actor
				fallthrough
			default:
				if data.TakeBackSince != "" && !r.added && r.stolen.IsZero() {
					r.stolen = e.At
				}
			}
			out[data.Fingerprint] = r
		}
		if len(evs) < page {
			return out, nil
		}
		f.AfterAt, f.AfterID = evs[len(evs)-1].At, evs[len(evs)-1].ID
	}
}

// serverUpstream reads the server's live upstream of a name; nil when there is none.
func serverUpstream(ctx context.Context, d Deps, name string) (*store.Upstream, error) {
	var cur *store.Upstream
	err := d.Store.InTx(ctx, "", func(tx *store.Tx) error {
		u, err := tx.GetUpstream(ctx, name)
		if err == nil {
			cur = &u
		}
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return cur, err
}

// planned is a section's absent upstream as a passthrough channel's check reads it
// (store.PassthroughUpstream): its kind, mode, visibility and fetch mode, defaulted as upstream add
// defaults them.
func planned(ub config.BootstrapUpstream) store.Upstream {
	u := store.Upstream{Kind: ub.Kind, Mode: cmp.Or(ub.Mode, store.ModeMirror), Visibility: cmp.Or(ub.Visibility, store.Private), FetchMode: ub.Fetch}
	if u.Mode == store.ModeMirror && u.FetchMode == "" {
		u.FetchMode = store.FetchEager
	}
	return u
}

// classify makes a check's answer a plan item: created, or refused; a source not reachable for now
// (or anything else) is the bootstrap's error.
func classify(err error, ub config.BootstrapUpstream, item itemFunc) error {
	name := ub.Name
	switch {
	case err == nil:
		item("upstream", name, Create, "%s", ub.Kind)
	case errors.Is(err, upstream.ErrSourceFetch):
		return err
	case errors.Is(err, store.ErrInvalid), errors.Is(err, store.ErrExists),
		errors.Is(err, upstream.ErrNoKeys), errors.Is(err, store.ErrNotFound), errors.Is(err, egress.ErrHostNotAllowed):
		item("upstream", name, Refused, "%v", err)
	default:
		return err
	}
	return nil
}

// takes reads what the plan compares a channel's takes with: the sources the section names, the
// section's tenant and upstreams counting as made.
type takes struct {
	ctx    context.Context
	d      Deps
	b      config.Bootstrap
	tenant *store.Tenant // the section's tenant, when it exists
	// upstreams are the section's: the server's row when it exists, else nil (made by the apply)
	upstreams map[string]*store.Upstream
}

// source resolves a source a channel names (tenant:<name> or upstream:<name>, the configuration
// checked the form) to its stored form, as SetFollow and SetSource resolve it: "" for the section's
// own tenant or upstream that the apply makes; why for one that is no source, or was removed.
func (tk takes) source(label string) (src, why string, err error) {
	if name, ok := strings.CutPrefix(label, store.SourceTenantPrefix); ok && name == tk.b.Tenant.Name {
		if tk.tenant == nil {
			return "", "", nil
		}
		return store.TenantSource(tk.tenant.ID), "", nil
	}
	if name, ok := strings.CutPrefix(label, store.SourceUpstreamPrefix); ok {
		if u, mine := tk.upstreams[name]; mine {
			if u == nil {
				return "", "", nil
			}
			return store.UpstreamSource(u.ID), "", nil
		}
	}
	src, err = tk.d.Store.ResolveSource(tk.ctx, label)
	if errors.Is(err, store.ErrNoSource) {
		// a deleted tenant (its name never reused) was removed (the coordinator's review of 5c-5)
		if _, aerr := tk.d.Store.ResolveAnySource(tk.ctx, label); aerr == nil {
			return "", label + " was removed", nil
		} else if !errors.Is(aerr, store.ErrNoSource) {
			return "", "", aerr
		}
		return "", label + " is no source: neither the section's nor one the server has", nil
	}
	if err != nil {
		return "", "", err
	}
	if live, err := tk.d.Store.LiveSource(tk.ctx, src); err != nil || !live {
		return "", label + " was removed", err
	}
	return src, "", nil
}

// checkTakes plans what each of the section's channels takes (spec 0053 phase 5c-5): a passthrough
// channel's upstream (made with the channel by CreatePassthrough, or by SetFollow in one that exists
// without a follow), a signed channel's hold, follows and rules, each checked as the service that
// sets it checks it, the section's tenant and upstreams counting as made. One that exists the same is
// Same; one that exists otherwise (another upstream, source, mode or hold) is Refused, nothing
// written (P37): the bootstrap never changes what an administrator set. One that is absent (a new
// channel's, or one removed since) is Create.
func checkTakes(ctx context.Context, d Deps, b config.Bootstrap, tenantExists bool, item itemFunc) error {
	tk := takes{ctx: ctx, d: d, b: b, upstreams: map[string]*store.Upstream{}}
	if tenantExists {
		t, err := d.Store.GetTenantAny(ctx, b.Tenant.Name)
		if err != nil {
			return err
		}
		if t.State != store.TenantActive || !t.DeletingAt.IsZero() {
			return nil // the tenant itself is refused: nothing more to check in it
		}
		tk.tenant = &t
	}
	for _, ub := range b.Upstreams {
		cur, err := serverUpstream(ctx, d, ub.Name)
		if err != nil {
			return err
		}
		tk.upstreams[ub.Name] = cur
	}
	for _, cb := range b.Channels {
		var ch *store.Channel
		if tk.tenant != nil {
			c, err := d.Store.GetChannel(ctx, b.Tenant.Name, cb.Name)
			switch {
			case err == nil:
				ch = &c
			case !errors.Is(err, store.ErrNotFound):
				return err
			}
		}
		if ch != nil && ch.Kind != cb.Kind {
			continue // the channel is refused (another kind): nothing more to check in it
		}
		var err error
		switch cb.Kind {
		case store.ChannelPassthrough:
			if cb.Upstream != "" {
				err = tk.passthrough(cb, ch, item)
			}
		case store.ChannelSigned:
			err = tk.signed(cb, ch, item)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// passthrough plans a passthrough channel's upstream, its one follow, checked as CreatePassthrough
// and SetFollow check it (store.PassthroughUpstream).
func (tk takes) passthrough(cb config.BootstrapChannel, ch *store.Channel, item itemFunc) error {
	key := passthroughKey(cb)
	var u store.Upstream
	if cur, mine := tk.upstreams[cb.Upstream]; mine && cur == nil {
		i := slices.IndexFunc(tk.b.Upstreams, func(x config.BootstrapUpstream) bool { return x.Name == cb.Upstream })
		u = planned(tk.b.Upstreams[i])
	} else if mine {
		u = *cur
	} else {
		cur, err := serverUpstream(tk.ctx, tk.d, cb.Upstream)
		if err != nil {
			return err
		}
		if cur == nil {
			item("passthrough", key, Refused, "upstream %s is neither the section's nor one the server has", cb.Upstream)
			return nil
		}
		u = *cur
	}
	if ch != nil {
		fs, err := tk.d.Store.Follows(tk.ctx, ch.ID)
		if err != nil {
			return err
		}
		if len(fs) > 0 {
			if u.ID != "" && len(fs) == 1 && fs[0].Source == store.UpstreamSource(u.ID) {
				item("passthrough", key, Same, "")
				return nil
			}
			label, err := tk.d.Store.SourceLabel(tk.ctx, fs[0].Source)
			if err != nil {
				return err
			}
			item("passthrough", key, Refused, "the channel follows %s: a passthrough channel's one follow is never changed", label)
			return nil
		}
	}
	if why := followRefusal(store.ChannelPassthrough, pkgtype.DuckDBExtension, 0, u); why != "" {
		item("passthrough", key, Refused, "%s", why)
		return nil
	}
	item("passthrough", key, Create, "")
	return nil
}

// signed plans a signed channel's hold (as SetChannelHold sets it), rules (SetSource) and follows
// (SetFollow): an upstream's source only in a channel of its package type (the bootstrap makes its
// channels of DuckDB extensions; one that exists may be of another type).
func (tk takes) signed(cb config.BootstrapChannel, ch *store.Channel, item itemFunc) error {
	if cb.Hold != "" {
		var have time.Duration
		if ch != nil {
			have = ch.Hold
		}
		want, err := cb.HoldDuration()
		if err == nil {
			// the ceiling in force (limits.ceilings.max_hold), so the apply never meets a hold
			// SetChannelHold refuses (the coordinator's review of 5c-5)
			err = store.ValidHold(want)
		}
		switch {
		case err != nil:
			item("hold", cb.Name, Refused, "%v", err)
		case have == want && ch == nil:
			// a new channel has no hold: nothing to plan for "0" (the coordinator's review of 5c-5)
		case have == want:
			item("hold", cb.Name, Same, "%s", want)
		case have == 0:
			// a hold of 0 is none: the store does not tell one an administrator cleared from none ever
			// set, so the section's is made (the coordinator's review of 5c-5)
			item("hold", cb.Name, Create, "%s", want)
		default:
			item("hold", cb.Name, Refused, "its hold differs (it is %s, not %s)", have, want)
		}
	}
	// fits is why a source may not be the channel's ("" when it may), as release.Service.sourceOfType
	// refuses it: the package type its names are of (store.SourceType; the section's upstream to make
	// brings DuckDB extensions; a tenant's, any type)
	fits := func(label, src string) (string, error) {
		if ch == nil {
			return "", nil
		}
		t := ""
		switch {
		case src != "":
			var err error
			if t, err = tk.d.Store.SourceType(tk.ctx, src); err != nil {
				return "", err
			}
		case strings.HasPrefix(label, store.SourceUpstreamPrefix):
			t = pkgtype.DuckDBExtension
		}
		if t != "" && t != ch.PackageType {
			return fmt.Sprintf("the channel serves %s, %s brings %s", ch.PackageType, label, t), nil
		}
		return "", nil
	}
	// resolve is a source's stored form and why it may not be the channel's
	resolve := func(label string) (string, string, error) {
		src, why, err := tk.source(label)
		if err != nil || why != "" {
			return src, why, err
		}
		why, err = fits(label, src)
		return src, why, err
	}
	var rules map[string]store.ChannelSource
	if ch != nil && len(cb.Rules) > 0 {
		var err error
		if rules, err = tk.d.Store.ChannelSources(tk.ctx, ch.ID); err != nil {
			return err
		}
	}
	for _, r := range cb.Rules {
		key := takeKey(cb.Name, r.Name)
		src, why, err := resolve(r.Source)
		if err != nil {
			return err
		}
		if why != "" {
			item("rule", key, Refused, "%s", why)
			continue
		}
		cur, had := rules[r.Name]
		// a rule naming a removed source counts as none (spec 0053 phase 4d): the section's rule takes
		// it over; one a follow wrote (mode follow) is taken over only when it names the section's
		// source, a change of its mode alone; naming another live source it differs, since taking it
		// over would stop serving the name (the coordinator's reviews of 5c-5)
		live := true
		if had {
			if live, err = tk.d.Store.LiveSource(tk.ctx, cur.Source); err != nil {
				return err
			}
		}
		switch {
		case !had:
			item("rule", key, Create, "%s %s", r.Source, r.Mode)
		case !live:
			label, err := tk.d.Store.SourceLabel(tk.ctx, cur.Source)
			if err != nil {
				return err
			}
			item("rule", key, Create, "%s %s (in place of a rule of the removed %s)", r.Source, r.Mode, label)
		case cur.Mode == store.RuleFollow && src != "" && cur.Source == src:
			item("rule", key, Create, "%s %s (in place of the follow's rule of the source)", r.Source, r.Mode)
		case src == "" || cur.Source != src:
			label, err := tk.d.Store.SourceLabel(tk.ctx, cur.Source)
			if err != nil {
				return err
			}
			whose := ""
			if cur.Mode == store.RuleFollow {
				whose = ", a follow's rule"
			}
			item("rule", key, Refused, "its source differs (it is %s%s, not %s)", label, whose, r.Source)
		case cur.Mode != r.Mode:
			item("rule", key, Refused, "its mode differs (it is %s, not %s)", cur.Mode, r.Mode)
		default:
			item("rule", key, Same, "%s %s", r.Source, r.Mode)
		}
	}
	for _, f := range cb.Follows {
		key := takeKey(cb.Name, f.Source)
		src, why, err := resolve(f.Source)
		if err != nil {
			return err
		}
		if why != "" {
			item("follow", key, Refused, "%s", why)
			continue
		}
		mode := store.RuleNone
		if ch != nil && src != "" {
			if mode, err = tk.d.Store.FollowMode(tk.ctx, ch.ID, src); err != nil {
				return err
			}
		}
		switch mode {
		case store.RuleNone:
			item("follow", key, Create, "%s", f.Mode)
		case f.Mode:
			item("follow", key, Same, "%s", f.Mode)
		default:
			item("follow", key, Refused, "its mode differs (it is %s, not %s)", mode, f.Mode)
		}
	}
	return nil
}

// upstreamDiff names the first field an existing upstream has otherwise than the section's
// (defaulted, so normalised as upstream add normalises it): an upstream is reused only when its spec
// is the section's, its keys, platforms and allowlist equal to the section's, more of them than the
// section lists differing too (spec 0053 phase 5b-6, the coordinator's review). The channels
// following it are their administrators' (spec 0053 phase 4d: it has no home channel; phase 5c-5:
// the section's channels that take it are planned by checkTakes).
func upstreamDiff(cur store.Upstream, want config.BootstrapUpstream) string {
	switch {
	case cur.Kind != want.Kind:
		return "kind"
	case cur.Prefix != want.Prefix:
		return "prefix"
	case cur.Mode != want.Mode:
		return "mode"
	case cur.Mode == store.ModeMirror && cur.FetchMode != cmp.Or(want.Fetch, store.FetchEager):
		return "fetch"
	case cur.Visibility != want.Visibility:
		return "visibility"
	case cur.Credential != want.Credential:
		return "credential"
	case !slices.Equal(slices.Sorted(slices.Values(cur.DuckDBVersions)), slices.Sorted(slices.Values(want.DuckDBVersions))):
		return "duckdb_versions" // spec 0053 phase 4b: its own matrix
	}
	// P27's reuse: the same spec, not one the section's is part of (the coordinator's review of 5b-6)
	if !sameSet(cur.Keys, want.Keys) {
		return "keys"
	}
	if !sameSet(cur.Platforms, want.Platforms) {
		return "platforms"
	}
	entries := want.StoreEntries()
	if len(cur.Entries) != len(upspec.Dedup(names(entries))) {
		return "allowlist"
	}
	for _, e := range entries {
		i := slices.IndexFunc(cur.Entries, func(x store.UpstreamEntry) bool { return x.Name == e.Name })
		if i < 0 {
			return "allowlist (" + e.Name + " is not on it)"
		}
		if have := cur.Entries[i]; !slices.Equal(upspec.Dedup(have.Versions), upspec.Dedup(e.Versions)) || have.Eager != e.Eager {
			return "allowlist entry " + e.Name
		}
	}
	return ""
}

// sameSet reports whether two lists hold the same values, each counted once.
func sameSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(upspec.Dedup(a))), slices.Sorted(slices.Values(upspec.Dedup(b))))
}

// names are entries' names.
func names(es []store.UpstreamEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Name
	}
	return out
}

// limitsChanged are the section's tenant limits that differ from the tenant's (all of them for a
// tenant not made yet).
func limitsChanged(tb config.BootstrapTenant, t store.Tenant, exists bool) (map[string]int64, error) {
	if tb.Limits == nil {
		return nil, nil
	}
	named, err := tb.Limits.Named(store.CurrentCeilings())
	if err != nil || !exists {
		return named, err
	}
	changed := map[string]int64{}
	for n, v := range named {
		if t.Limits.Get(n) != v {
			changed[n] = v
		}
	}
	return changed, nil
}

// limitsDetail names limits and their values, in the limits' order: "bytes 1073741824, channels unlimited".
func limitsDetail(l map[string]int64) string {
	var parts []string
	for _, n := range store.LimitNames {
		if v, ok := l[n]; ok {
			parts = append(parts, fmt.Sprintf("%s %v", n, tenants.LimitValue(v)))
		}
	}
	return strings.Join(parts, ", ")
}
