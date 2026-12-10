package release

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/blob"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Errors.
var (
	ErrState = errors.New("release: not allowed in this state")
	ErrSlot  = errors.New("release: the slot holds another body; a fix is a new version")
	// ErrBlocked is a body banned in the tenant (spec 0008).
	ErrBlocked = errors.New("release: the body is blocked in this tenant")
	// ErrConflict is an upstream build for a slot that holds another body (spec 0009).
	ErrConflict = errors.New("release: the slot holds another body")
	// ErrOtherSource is a release of a name another source holds in the channel (spec 0031); the
	// error is a *SourceError, which names the source.
	ErrOtherSource = errors.New("release: another source holds the name in this channel")
	// ErrPackageType is a build placed or followed into a channel of another
	// package type (spec 0034), or an intake of a type this server has none for.
	ErrPackageType = errors.New("release: the channel serves another package type")
	// errDelayed is an automatic placement within the channel's delay (spec 0053: the one delay):
	// the placement pass looks again when it ends.
	errDelayed = errors.New("release: within the channel's delay")
	// ErrUsage is a catalogue's use that could not be read for an intake's room (spec 0038): the
	// intake is refused as an error, never as the file's fault (an upstream's cell is failed).
	ErrUsage = errors.New("release: the catalogue's use could not be read")
	// ErrRetired is an insert into the slot of a retired release (spec 0042): an administrator restores
	// it instead.
	ErrRetired = errors.New("release: retired")
)

// sameType refuses a build of one type into a channel of another (spec 0034: 409).
func sameType(c store.Channel, b store.Build) error {
	if b.PackageType != c.PackageType || !pkgtype.Known(c.PackageType) {
		return fmt.Errorf("%w: the channel %s serves %s, the build is %s", ErrPackageType, c.Name, c.PackageType, b.PackageType)
	}
	return nil
}

// SourceError is a release refused because another source holds its name in the channel (spec
// 0031): the channel's administrator switches the source to let it in. Source is as answers show it
// (upstream:<name>, tenant:<name>).
type SourceError struct{ Name, Source string }

func (e *SourceError) Error() string {
	return fmt.Sprintf("release: the channel serves %s from %s; its administrator switches the source to let this one in", e.Name, e.Source)
}

// Is makes a SourceError an ErrOtherSource.
func (e *SourceError) Is(target error) bool { return target == ErrOtherSource }

// checkSource refuses a release of a name another source holds in the channel (spec 0031); a rule
// naming a removed source counts as none (spec 0053 phase 4d, the owner's: nothing succeeds it).
// selected says the name has a rule of the release's source.
func checkSource(ctx context.Context, tx *store.Tx, tenantID, channelID, name, source string) (selected bool, err error) {
	sel, had, err := tx.ChannelSourceOf(ctx, channelID, name)
	if err != nil || !had || sel.Source == source {
		return had, err
	}
	if live, err := tx.LiveSource(ctx, sel.Source); err != nil || !live {
		return false, err
	}
	label, err := tx.SourceLabel(ctx, sel.Source)
	if err != nil {
		return false, err
	}
	return true, &SourceError{Name: name, Source: label}
}

// SignerOpener opens a key's signer, checked against the stored key (keys.Service.OpenSigner).
type SignerOpener interface {
	OpenSigner(ctx context.Context, k store.Key) (signer.Signer, error)
}

// Service manages builds and releases.
type Service struct {
	Store   *store.Store
	Blob    *blob.Service
	Signers SignerOpener
	Authz   authz.Authorizer
	// MayPublish reports whether a private upstream's credential (spec 0009 phase 3), or a bundle
	// import's "bundle:<prefix>" pseudo-credential (spec 0014), allows the releases it brought to be
	// public, in any tenant (spec 0053 phase 5b-6: the server's credentials); nil allows none. A
	// credential row is read (spec 0053 phase 5b-4): through tx when the caller is inside one, else nil;
	// arrived is the build's arrival (zero: now), so a row made after it allows nothing of it.
	MayPublish func(ctx context.Context, tx *store.Tx, credential string, arrived time.Time) bool

	// MaxBytes bounds a source's backlog in the catalogue, its stored bodies (spec 0033:
	// catalogue.max_bytes; spec 0053 phase 5b-1); 0: no bound.
	MaxBytes int64
	// KeepLanded is how many versions of a name, platform and slot from an upstream the trim keeps
	// landed (spec 0053 phase 5a: catalogue.keep_landed; phase 5b-1: upstream sources only); 0:
	// DefaultKeepLanded.
	KeepLanded int
	// TenantKeysOff is publishers.tenant_keys off (spec 0053 phase 5b-1): a tenant's principals
	// upload no build by hand (its keys, which a server administrator adds, still publish); its
	// administrators still write its metadata and documents and take back its versions.
	TenantKeysOff bool

	// Meta bounds an entry's metadata (spec 0050: the metadata block's settings). The zero value
	// takes no metadata.
	Meta MetaLimits

	// PurgeOff refuses purges (spec 0016 phase 2): replicas may still run a version that does not
	// know purged slots and would refill them. kista sets it while gc.interval is 0 (the rollout
	// not declared done).
	PurgeOff bool

	// RetentionInterval is the scheduled retention pass's interval (spec 0042: retention.interval; 0:
	// none), what a channel's next run is reckoned from.
	RetentionInterval time.Duration

	// Log is where the service logs what no caller answers for (spec 0053 phase 5b-1: an eviction for
	// room); nil: slog's default.
	Log *slog.Logger

	// kick holds the placement pass's Kick (SetKick: a kickFn): PlaceArrivals calls it once it placed
	// what it places at once, so the other channels taking the arrival do not wait for the pass's
	// interval. An atomic.Value, which a test's copy of the service may copy.
	kick atomic.Value

	beforeResign     func([]store.Release)       // tests: between reading a re-sign batch and inserting it
	beforeMetaCommit func()                      // tests: between a metadata write's checks (and upload) and its transaction
	beforeTell       func() error                // tests: before a tell's transaction (spec 0041); an error fails the tell
	beforeRetire     func()                      // tests: between the retention pass's look and a retirement's transaction
	beforeInsert     func(store.DueRule, []item) // tests: between a rule's look and its inserts (spec 0053 phase 4c)
	beforeFanOut     func() error                // tests: before a take-back's fan-out (spec 0053 phase 5b-1); an error fails it
}

// CredentialOf is the private upstream credential a release came through (its provenance's
// "credential", carried by a placement), "" for none.
func CredentialOf(r store.Release) string {
	if r.Origin != store.OriginUpstream && r.Origin != store.OriginPlacement || r.Provenance == "" {
		return ""
	}
	var p struct {
		Credential string `json:"credential"`
	}
	_ = json.Unmarshal([]byte(r.Provenance), &p)
	return p.Credential
}

// SetKick sets what PlaceArrivals calls, with the arrival's source, once it has placed it where it
// places at once (spec 0053 phase 5b-6, the coordinator's reviews: the placement pass looks at the
// source's other follows and rules then); nil sets none.
func (s *Service) SetKick(kick func(source string)) { s.kick.Store(kickFn{kick}) }

// kickFn is what Service.kick holds (an atomic.Value holds one type, never nil).
type kickFn struct{ f func(string) }

// kicked calls the placement pass's Kick for a source, when one is set.
func (s *Service) kicked(source string) {
	if k, ok := s.kick.Load().(kickFn); ok && k.f != nil {
		k.f(source)
	}
}

// log is the service's logger.
func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func lockKey(channelID string) string { return "kista/channel/" + channelID }

// upstreamLocks are the locks of the upstreams whose builds items holds, shared, sorted (spec 0053
// phase 5b-6: an upstream's own lock, exclusive for its changes, before any channel lock; shared, so
// placements of one upstream's builds into many channels do not wait for each other).
func upstreamLocks(items []item) []string {
	var out []string
	for _, it := range items {
		if id, ok := strings.CutPrefix(it.b.Source, store.SourceUpstreamPrefix); ok {
			out = append(out, store.Shared(store.UpstreamLock(id)))
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(out)))
}

// ChannelLock is a channel's lock, which every release into it takes.
func ChannelLock(channelID string) string { return lockKey(channelID) }

// AddOptions are the choices of an upload into the catalogue (spec 0033): the tenant's own, or a
// publication.
type AddOptions struct {
	Name string
	// PackageType is the type a publication into the catalogue names (spec 0034: ?type=, "": the
	// default).
	PackageType string
	Private     bool
	// Publish, when set, makes this a publication (spec 0008): the caller needs publish on the name,
	// the declared version and platform must be the footer's.
	Publish *Publication
	// NoWait fails with blob.ErrBusy instead of waiting for an ingest slot.
	NoWait bool
}

// Publication is what a publisher declares about an upload: one of the tenant's keys, or a principal
// holding publish (spec 0053 phase 5a-3: both publish as the tenant).
type Publication struct {
	Version, Platform string
	Provenance        string // JSON, recorded on the build
	// KeyID is the tenant's publisher key that signed the request (spec 0023), recorded on a new build:
	// removing it with take_back_since takes back the versions it published since then (spec 0053
	// phase 5b-1).
	// "": none. catalogue.arrival names it, with its KeyFingerprint.
	KeyID, KeyFingerprint string
}

func (o AddOptions) visibility() string {
	if o.Private {
		return store.Private
	}
	return store.Public
}

// item is one release to insert: a Build and the release's choices.
type item struct {
	b store.Build
	// tenant is the tenant an intake's item arrives in (spec 0053 phase 5a-4: its source's; a build
	// names none), read by the intake and land only; a placement leaves it empty and uses its
	// channel's tenant
	tenant             string
	visibility         string
	notCurrent         bool
	origin, provenance string
	// keyFingerprint is the publisher key's fingerprint of a key's publication (catalogue.arrival)
	keyFingerprint string
	// source is whose release it is (spec 0031): the channel takes it only from the name's source
	source          string
	originSignature []byte // an upstream release's (spec 0009)
	// keys are the build's licence keys, recorded for each of keySources, of kind keyKind (spec 0021)
	keys       []store.LicenseKey
	keyKind    string
	keySources []string
	// auto is an automatic placement (spec 0033: a rule's, a follow's): it waits for the channel's
	// delay (spec 0053: the one delay).
	auto bool
	// hand is a placement by hand (spec 0053): where its name has no rule, it writes the manual rule.
	// Any other placement is a rule's, and places nothing where the rule is gone.
	hand bool
}

// checkUpstreamSlot finds an upstream item's slot (spec 0009): the release of the same body in any
// state with any choices is the existing one, so an administrator's changes survive every run;
// another body, a purged slot (spec 0016), or an ABI the slot's releases do not mix with, is a
// conflict.
func checkUpstreamSlot(cands []store.Candidate, b store.Build) (*store.Release, error) {
	for _, c := range cands {
		if (c.ABI == store.ABICStruct) != (b.ABI == store.ABICStruct) {
			return nil, fmt.Errorf("%w: %s %s on %s has %s releases%s", ErrConflict, b.Name, b.PackageVersion, b.Platform, c.ABI, purgedNote(c))
		}
		if c.Slot != b.Slot() {
			continue
		}
		if c.BodyHash != b.BodyHash || c.State == store.ReleasePurged {
			return nil, fmt.Errorf("%w (%s %s %s %s%s)", ErrConflict, b.Name, b.PackageVersion, b.Platform, c.Slot, purgedNote(c))
		}
		r := c.Release
		return &r, nil
	}
	return nil, nil
}

func purgedNote(c store.Candidate) string {
	if c.State == store.ReleasePurged {
		return ", purged"
	}
	return ""
}

// checkSlot finds the release in its slot. The same body with the same choices is the existing
// release; another body, other choices, or mixing c_struct with cpp builds are refused, and so is
// any body for a retired release's slot (spec 0042: it is restored, never arrives again).
func checkSlot(cands []store.Candidate, it item) (*store.Release, error) {
	b := it.b
	for _, c := range cands {
		if (c.ABI == store.ABICStruct) != (b.ABI == store.ABICStruct) {
			return nil, fmt.Errorf("%w: %s %s on %s already has %s releases%s; c_struct and exact-version builds do not mix",
				ErrSlot, b.Name, b.PackageVersion, b.Platform, c.ABI, purgedNote(c))
		}
		if c.Slot != b.Slot() {
			continue
		}
		if c.State == store.ReleasePurged {
			return nil, fmt.Errorf("%w: %s %s %s %s was purged; a fix is a new version", ErrSlot, b.Name, b.PackageVersion, b.Platform, c.Slot)
		}
		if c.State == store.ReleaseRetired {
			return nil, fmt.Errorf("%w: %s %s %s %s is retired in this channel; restore it (release %s)",
				ErrRetired, b.Name, b.PackageVersion, b.Platform, c.Slot, c.ID)
		}
		if c.BodyHash != b.BodyHash {
			return nil, fmt.Errorf("%w (%s %s %s %s)", ErrSlot, b.Name, b.PackageVersion, b.Platform, c.Slot)
		}
		if c.State == store.ReleaseYanked {
			return nil, fmt.Errorf("%w: %s %s %s %s holds this build and is yanked; a fix is a new version",
				ErrSlot, b.Name, b.PackageVersion, b.Platform, c.Slot)
		}
		if c.Visibility != it.visibility || (c.Seq == 0) != it.notCurrent {
			return nil, fmt.Errorf("%w: %s %s %s %s holds this build as %s/%s; change it with release public|private or release current",
				ErrState, b.Name, b.PackageVersion, b.Platform, c.Slot, c.State, c.Visibility)
		}
		r := c.Release
		return &r, nil
	}
	return nil, nil
}

func activeKey(ctx context.Context, st *store.Store, channelID string) (store.Key, error) {
	keys, err := st.ListKeys(ctx, channelID)
	if err != nil {
		return store.Key{}, err
	}
	for _, k := range keys {
		if k.State == store.KeyActive {
			return k, nil
		}
	}
	return store.Key{}, fmt.Errorf("%w: the channel has no active key", ErrState)
}

// sign signs a body hash with a key and verifies the result against the key's stored public key.
func (s *Service) sign(ctx context.Context, k store.Key, h extfile.BodyHash) ([]byte, error) {
	sg, err := s.Signers.OpenSigner(ctx, k)
	if err != nil {
		return nil, err
	}
	sig, err := sg.Sign(ctx, h)
	if err != nil {
		return nil, err
	}
	pub, err := x509.ParsePKIXPublicKey(k.PublicKey)
	rsaPub, ok := pub.(*rsa.PublicKey)
	if err != nil || !ok {
		return nil, errors.New("release: the stored key is not an RSA key")
	}
	if _, ok := extfile.Verify(h, sig, []*rsa.PublicKey{rsaPub}); !ok {
		return nil, errors.New("release: the signer's signature does not verify against the stored key")
	}
	return sig, nil
}

func parseHash(hexHash string) (extfile.BodyHash, error) {
	var h extfile.BodyHash
	if len(hexHash) != 64 {
		return h, errors.New("release: bad body hash")
	}
	for i := range h {
		var v byte
		for _, c := range hexHash[2*i : 2*i+2] {
			v <<= 4
			switch {
			case c >= '0' && c <= '9':
				v |= byte(c - '0')
			case c >= 'a' && c <= 'f':
				v |= byte(c-'a') + 10
			default:
				return h, errors.New("release: bad body hash")
			}
		}
		h[i] = v
	}
	return h, nil
}

// required are the keys a new release must be signed by: the active key and the serving key (the
// active key when the channel has none yet).
func required(keys []store.Key, serving string) ([]store.Key, error) {
	var out []store.Key
	for _, k := range keys {
		if k.State == store.KeyActive || k.ID == serving {
			out = append(out, k)
		}
	}
	if !slices.ContainsFunc(out, func(k store.Key) bool { return k.State == store.KeyActive }) {
		return nil, fmt.Errorf("%w: the channel has no active key", ErrState)
	}
	return out, nil
}

// insert signs outside any transaction and inserts the releases under the channel lock, all or
// none, retrying while the keys it needs change underneath. It returns the releases (existing ones
// for items whose slot already holds them with the same choices) and whether all of them existed.
// eventFn writes the event of the releases an insert made (spec 0010), in its transaction.
type eventFn func(tx *store.Tx, c store.Channel, made []store.Release) error

func (s *Service) insert(ctx context.Context, a authz.Actor, channelID string, items []item, event eventFn) ([]store.Release, bool, error) {
	hashes := make([]extfile.BodyHash, len(items))
	for i, it := range items {
		h, err := parseHash(it.b.BodyHash)
		if err != nil {
			return nil, false, err
		}
		hashes[i] = h
	}
	sigs := make([]map[string][]byte, len(items))
	for i := range sigs {
		sigs[i] = map[string][]byte{}
	}
	keys, err := s.Store.ListKeys(ctx, channelID)
	if err != nil {
		return nil, false, err
	}
	ch, err := s.channelByID(ctx, channelID)
	if err != nil {
		return nil, false, err
	}
	// a passthrough channel's releases carry DuckDB's signature only (spec 0009): no keys
	passthrough := ch.Kind == store.ChannelPassthrough
	var need []store.Key
	if !passthrough {
		if need, err = required(keys, ch.ServingKeyID); err != nil {
			return nil, false, err
		}
	}
	for attempt := 0; attempt < 4; attempt++ {
		for i := range items {
			for _, k := range need {
				if sigs[i][k.ID] != nil {
					continue
				}
				sig, err := s.sign(ctx, k, hashes[i])
				if err != nil {
					if k.State != store.KeyActive {
						return nil, false, fmt.Errorf("signing with the serving key %s (the old one until a re-sign moves it: kista admin key resign): %w", k.Fingerprint, err)
					}
					return nil, false, err
				}
				sigs[i][k.ID] = sig
			}
		}
		var out, made []store.Release
		existing := 0
		need = nil
		// an upstream's builds' inserts take its lock first (spec 0009; spec 0053 phase 5b-6: the
		// upstream's own lock, sorted, before the channel's): spec 0039's check of a discovered name is
		// made under it
		locks := append(upstreamLocks(items), lockKey(channelID))
		err := s.Store.InTxLocks(ctx, locks, func(tx *store.Tx) error {
			out, made, existing, need = nil, nil, 0, nil
			bump := false // a cleared source set again by its release (spec 0031)
			c, err := tx.ChannelByID(ctx, channelID)
			if err != nil {
				return err
			}
			for _, it := range items { // spec 0034: a channel takes builds of its type only
				if err := sameType(c, it.b); err != nil {
					return err
				}
			}
			// a passthrough channel takes nothing while its upstream does not fit it (P25), read under
			// the upstream's lock, which a change takes exclusive
			if unfit, err := passthroughUnfit(ctx, tx, c); err != nil || unfit {
				if err == nil {
					err = errUnfit
				}
				return err
			}
			keys, err := tx.ChannelKeys(ctx, channelID)
			if err != nil {
				return err
			}
			var req []store.Key
			if c.Kind != store.ChannelPassthrough {
				if req, err = required(keys, c.ServingKeyID); err != nil {
					return err
				}
			}
			for _, k := range req {
				for i := range items {
					if sigs[i][k.ID] == nil {
						need = append(need, k)
						break
					}
				}
			}
			if len(need) > 0 {
				return errResign
			}
			live := map[string]bool{}
			for _, k := range keys {
				live[k.ID] = k.State != store.KeyRetired
			}
			capis, err := tx.ChannelCAPIs(ctx, channelID)
			if err != nil {
				return err
			}
			upVis := map[string]string{} // a mirror's upstream's visibility, read once per source in this transaction
			for i, it := range items {
				b := it.b
				// spec 0053 phase 5b-5: a channel takes a build of any source, whatever placed it (a rule, a
				// follow, by hand); phase 5b-6: any upstream's, the server's
				// spec 0008: a body blocked after the caller's first check is never released
				if blocked, err := tx.Blocked(ctx, c.TenantID, b.BodyHash); err != nil || blocked {
					if err == nil {
						err = ErrBlocked
					}
					return err
				}
				// spec 0031: only the name's source in the channel lands; a placement by hand sets it
				// where the name has none, or a removed source's (spec 0053: the manual rule)
				selected, err := checkSource(ctx, tx, c.TenantID, channelID, b.Name, it.source)
				if err != nil {
					return err
				}
				if !selected && !it.hand {
					return fmt.Errorf("%w: the channel has no rule of %s any more", ErrState, b.Name)
				}
				// spec 0053 phase 4d (post-PR review): a rule's placement of a removed source's build is
				// never made, nor one by hand (phase 5b-5, the owner's: its releases stay, no new ones;
				// phase 5b-6: a removed upstream's leftovers are no tenant's)
				if live, err := tx.LiveSource(ctx, it.source); err != nil {
					return err
				} else if !live && !it.hand {
					return fmt.Errorf("%w: %s %s %s", store.ErrSourceGone, b.Name, b.PackageVersion, b.Platform)
				} else if !live {
					label, err := tx.SourceLabel(ctx, it.source) // what errors name: the source as answers name it
					if err != nil {
						return err
					}
					return leftover(label)
				}
				if it.b.Source != it.source {
					return fmt.Errorf("release: a build of %s released as %s's", it.b.Source, it.source)
				}
				// spec 0033 phase B: a withdrawn entry reaches no channel, nor is its release there
				// answered as made (read with a row lock its withdrawal's update waits for)
				if withdrawn, err := tx.BuildWithdrawn(ctx, b.ID); err != nil {
					return err
				} else if withdrawn {
					return fmt.Errorf("%w: %s %s %s", store.ErrWithdrawn, b.Name, b.PackageVersion, b.Platform)
				}
				cands, err := tx.SlotCandidates(ctx, channelID, it.source, b.Name, b.PackageVersion, b.Platform)
				if err != nil {
					return err
				}
				check := checkSlot
				if it.origin == store.OriginUpstream {
					check = func(cands []store.Candidate, it item) (*store.Release, error) { return checkUpstreamSlot(cands, it.b) }
				}
				ex, err := check(cands, it)
				if err != nil {
					return err
				}
				if ex != nil {
					if !selected { // spec 0031: the same body placed again by hand sets a cleared source
						if err := setSource(ctx, tx, a, c, b.Name, it.source, store.RuleManual); err != nil {
							return err
						}
						bump = true
					}
					out = append(out, *ex)
					existing++
					continue
				}
				if err := servable(capis, b); err != nil {
					return err
				}
				// spec 0053 phase 4c (review): an automatic placement made current is checked again
				// under the channel's lock against what the source serves now: when a newer version of
				// the source is live in one of its cells (placed since the look, by a concurrent arrival
				// or pass), it is not made, as a look now would never place it
				if it.auto && !it.notCurrent {
					if superseded, err := newerLive(ctx, tx, c.TenantID, channelID, capis, it); err != nil {
						return err
					} else if superseded {
						return fmt.Errorf("%w: %s %s %s", errSuperseded, b.Name, b.PackageVersion, b.Platform)
					}
				}
				// spec 0053: a mirror's release is public only while its upstream is, read again under the
				// upstream's lock its visibility change takes (a passthrough channel's upstream is public
				// by nature, or the channel serves nothing: phase 5b-6, P25)
				if it.visibility == store.Public && it.source != store.TenantSource(c.TenantID) {
					vis, read := upVis[it.source]
					if !read {
						if vis, err = buildVisibility(ctx, tx, b); err != nil {
							return err
						}
						upVis[it.source] = vis
					}
					if vis != store.Public {
						it.visibility = store.Private
					}
				}
				if err := heldNow(ctx, tx, c, it); err != nil { // spec 0033 phase A2
					return err
				}
				r := store.Release{TenantID: c.TenantID, ChannelID: channelID, BuildID: b.ID, Name: b.Name, Source: it.source,
					PackageVersion: b.PackageVersion, Platform: b.Platform, Slot: b.Slot(), State: store.ReleaseActive,
					Visibility: it.visibility, Origin: it.origin, Provenance: it.provenance, OriginSignature: it.originSignature}
				if !it.notCurrent {
					if r.Seq, err = tx.NextSeq(ctx, channelID); err != nil {
						return err
					}
				}
				if err := tx.InsertRelease(ctx, &r, a.String()); err != nil {
					return err
				}
				// spec 0053 phase 4d (post-PR review): the rule's source's first current release ends the
				// rule's replacement of a removed source for good (a not-current one does not)
				if r.Seq > 0 {
					if err := tx.ClearReplaced(ctx, channelID, r.Name, r.Source); err != nil {
						return err
					}
				}
				for id, sig := range sigs[i] {
					if live[id] {
						if err := tx.InsertSignature(ctx, r.ID, channelID, id, sig); err != nil {
							return err
						}
					}
				}
				if !selected {
					if err := setSource(ctx, tx, a, c, b.Name, it.source, store.RuleManual); err != nil {
						return err
					}
				}
				out = append(out, r)
				made = append(made, r)
			}
			// spec 0021: the keys a trusted intake carried, with its release, in one transaction
			for _, it := range items {
				if err := recordKeys(ctx, tx, it.b, it); err != nil {
					return err
				}
			}
			if existing == len(items) {
				if bump {
					return tx.BumpReleaseVersion(ctx, channelID)
				}
				return nil
			}
			if event != nil {
				if err := event(tx, c, made); err != nil {
					return err
				}
			}
			if c.ServingKeyID == "" {
				for _, k := range req {
					if k.State == store.KeyActive {
						if err := tx.SetServingKey(ctx, channelID, "", k.ID); err != nil {
							return err
						}
					}
				}
			}
			return tx.BumpReleaseVersion(ctx, channelID)
		})
		if errors.Is(err, errResign) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		return out, existing == len(items), nil
	}
	return nil, false, errors.New("release: the channel's keys kept changing; try again")
}

// errSuperseded refuses an automatic placement made current when a newer version of its source is
// live in one of its cells (spec 0053 phase 4c, review): placed since the look that chose it. The
// placement pass and arrivals take it as nothing placed.
var errSuperseded = errors.New("release: a newer version of the source is live in the channel")

// newerLive reports, in the transaction holding the channel's lock, whether a version of the item's
// source newer than the item's, in the source's order (an upstream's read again here: its cells and
// arrivals), is live (an active release) in a cell of the channel the item's build serves.
func newerLive(ctx context.Context, tx *store.Tx, tenantID, channelID string, capis map[string][]store.CAPI, it item) (bool, error) {
	rels, err := tx.SourceReleases(ctx, channelID, it.source, it.b.Name)
	if err != nil || len(rels) == 0 {
		return false, err
	}
	order := versionOrder(byStrings)
	if id, ok := strings.CutPrefix(it.source, store.SourceUpstreamPrefix); ok {
		builds, err := tx.SourceBuilds(ctx, it.b.PackageType, it.source, it.b.Name)
		if err != nil {
			return false, err
		}
		cells, err := tx.CellBodies(ctx, id, it.b.Name)
		if err != nil {
			return false, err
		}
		order = orderOf(it.source, builds, cells[it.b.Name])
	}
	sv := newServed(rels, capis, order)
	for _, k := range sv.cells(it.b) {
		if v, ok := sv.live[k]; ok && order([]cell{k}, v, it.b.PackageVersion) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// heldNow refuses an automatic placement of an item's entry within the channel's delay (spec 0053:
// the one delay), read under the channel lock; a build the collector removed meanwhile is
// ErrBuildGone for any placement.
func heldNow(ctx context.Context, tx *store.Tx, c store.Channel, it item) error {
	created, err := tx.BuildCreatedAt(ctx, it.b.ID)
	if err != nil || !it.auto {
		return err
	}
	if at := (store.Build{CreatedAt: created}).DelayedIn(c.Hold); at.After(tx.Now()) {
		return fmt.Errorf("%w: %s %s %s waits until %s", errDelayed, it.b.Name, it.b.PackageVersion, it.b.Platform, at.UTC().Format(time.RFC3339))
	}
	return nil
}

// setSource sets a name's source in a channel with its first placement by hand (spec 0031; spec 0053:
// mode manual), where the name had no rule or a removed source's (before: its label). The event
// names the sources as answers do, and the rule's mode.
func setSource(ctx context.Context, tx *store.Tx, a authz.Actor, c store.Channel, name, source, mode string) error {
	prev, err := tx.SetChannelRule(ctx, c.ID, name, source, mode, a.String())
	if err != nil {
		return err
	}
	label, err := tx.SourceLabel(ctx, source)
	if err != nil {
		return err
	}
	before := ""
	if prev.Source != "" {
		if before, err = tx.SourceLabel(ctx, prev.Source); err != nil {
			return err
		}
	}
	f := map[string]any{"name": name, "source": label, "before": before, "mode": mode}
	return tx.Event(ctx, c.TenantID, a.String(), "source.set", "channel:"+c.Name+"/ext:"+name, f)
}

// servable checks that a channel serves a build: its exact DuckDB version (cpp, c_struct_unstable),
// or a DuckDB version whose C API maximum accepts it (c_struct).
func servable(capis map[string][]store.CAPI, b store.Build) error {
	if b.ABI == store.ABICStruct {
		if b.CAPI == nil || !acceptsAny(capis, *b.CAPI) {
			return fmt.Errorf("%w: no DuckDB version the channel serves accepts C API %s (%s %s %s)",
				store.ErrInvalid, b.CAPI, b.Name, b.PackageVersion, b.Platform)
		}
		return nil
	}
	if _, ok := capis[b.DuckDBVersion]; !ok {
		return fmt.Errorf("%w: the channel does not serve DuckDB %s (%s %s %s); add the version to it first",
			store.ErrInvalid, b.DuckDBVersion, b.Name, b.PackageVersion, b.Platform)
	}
	return nil
}

// acceptsAny reports whether a DuckDB version of the channel accepts a c_struct build's C API.
func acceptsAny(capis map[string][]store.CAPI, c store.CAPI) bool {
	for _, maxima := range capis {
		for _, m := range maxima {
			if m.Accepts(c) {
				return true
			}
		}
	}
	return false
}

var errResign = errors.New("release: keys changed")

// errUnfit is a placement into a passthrough channel while its upstream does not fit it (spec 0053
// phase 5b-6, P25, the coordinator's review): nothing is placed there then, so what it serves once the
// upstream fits again is placed with the upstream's visibility then; the pass looks again (the
// upstream's change to fit makes the channel's follow and rules due afresh).
var errUnfit = errors.New("release: the passthrough channel's upstream does not fit it now")

// passthroughUnfit reports whether a channel is a passthrough one whose followed upstream does not
// fit it now (store.PassthroughUpstream), read in tx: a removed upstream, or none followed, does not.
func passthroughUnfit(ctx context.Context, tx *store.Tx, c store.Channel) (bool, error) {
	if c.Kind != store.ChannelPassthrough {
		return false, nil
	}
	fs, err := tx.FollowsTx(ctx, c.ID)
	if err != nil || len(fs) != 1 {
		return err == nil, err
	}
	id, ok := strings.CutPrefix(fs[0].Source, store.SourceUpstreamPrefix)
	if !ok {
		return true, nil
	}
	u, err := tx.GetUpstreamByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return true, nil
	}
	return err == nil && store.PassthroughUpstream(u) != nil, err
}

// unfitNow is passthroughUnfit in a transaction of its own (a look's check before it places).
func (s *Service) unfitNow(ctx context.Context, c store.Channel) (bool, error) {
	if c.Kind != store.ChannelPassthrough {
		return false, nil
	}
	unfit := false
	err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		unfit, err = passthroughUnfit(ctx, tx, c)
		return err
	})
	return unfit, err
}

func (s *Service) channelByID(ctx context.Context, id string) (store.Channel, error) {
	var c store.Channel
	err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		c, err = tx.ChannelByID(ctx, id)
		return err
	})
	return c, err
}

// List lists a channel's releases (optionally of one name: an administrator of that extension may,
// and the principals holding publish or promote on it, spec 0008; never a publisher key), newest
// first.
func (s *Service) List(ctx context.Context, a authz.Actor, tenant, channel, name string) ([]store.Candidate, error) {
	if err := s.mayRead(ctx, a, tenant, channel, name); err != nil {
		return nil, err
	}
	ch, err := s.Store.GetChannel(ctx, tenant, channel)
	if err != nil {
		return nil, err
	}
	return s.Store.ListReleases(ctx, ch.ID, name)
}

// mayRead allows an extension's administrators and, for one name, the principals holding promote on
// it (spec 0053 phase 5b-1: publish is no grant's).
func (s *Service) mayRead(ctx context.Context, a authz.Actor, tenant, channel, name string) error {
	res := authz.Resource{Tenant: tenant, Channel: channel, Package: name}
	err := s.Authz.Allow(ctx, a, authz.VerbAdmin, res)
	if name == "" || !errors.Is(err, authz.ErrDenied) {
		return err
	}
	return s.Authz.Allow(ctx, a, authz.VerbPromote, res)
}

// Change is a change to one release.
type Change string

// Changes.
const (
	Yank        Change = "yank"
	Deprecate   Change = "deprecate"
	Activate    Change = "activate"
	MakeCurrent Change = "current"
	SetPublic   Change = "public"
	SetPrivate  Change = "private"
	// Restore returns a retired release to the state it came from (spec 0042).
	Restore Change = "restore"
)

// Apply changes one release of a channel. With a name, the release must be of that extension (an
// administrator of the extension may change it); a non-zero expected version must be the release's.
func (s *Service) Apply(ctx context.Context, a authz.Actor, tenant, channel, name, id string, c Change, expected int64) (store.Release, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant, Channel: channel, Package: name}); err != nil {
		return store.Release{}, err
	}
	ch, err := s.Store.GetChannel(ctx, tenant, channel)
	if err != nil {
		return store.Release{}, err
	}
	var out store.Release
	err = s.Store.InTenantTx(ctx, ch.TenantID, []string{lockKey(ch.ID)}, func(tx *store.Tx) error {
		r, err := tx.GetRelease(ctx, ch.ID, id)
		if err != nil {
			return err
		}
		if name != "" && r.Name != name {
			return fmt.Errorf("%w: release %s", store.ErrNotFound, id) // another extension's id
		}
		if expected != 0 && r.Version != expected {
			return store.ErrConflict
		}
		refuse := func() error { return fmt.Errorf("%w: %q is not allowed on a %s release", ErrState, c, r.State) }
		if c == Activate || c == MakeCurrent || c == SetPublic || c == Restore {
			// spec 0033 phase B: a withdrawn entry's release is never made active, current or public again,
			// nor restored (spec 0042) (read with a row lock its withdrawal's update waits for)
			if withdrawn, err := tx.BuildWithdrawn(ctx, r.BuildID); err != nil {
				return err
			} else if withdrawn {
				return fmt.Errorf("%w: the release's build was withdrawn: it is served nowhere", store.ErrWithdrawn)
			}
		}
		actor := a.String()
		switch c {
		case Yank:
			if r.State == store.ReleaseYanked {
				return refuse()
			}
			err = tx.SetReleaseState(ctx, &r, store.ReleaseYanked, actor)
		case Deprecate:
			if r.State != store.ReleaseActive {
				return refuse()
			}
			err = tx.SetReleaseState(ctx, &r, store.ReleaseDeprecated, actor)
		case Activate:
			if r.State != store.ReleaseDeprecated {
				return refuse()
			}
			err = tx.SetReleaseState(ctx, &r, store.ReleaseActive, actor)
		case MakeCurrent:
			if r.State != store.ReleaseActive {
				return refuse()
			}
			var seq int64
			if seq, err = tx.NextSeq(ctx, ch.ID); err == nil {
				err = tx.SetReleaseSeq(ctx, &r, seq, actor)
			}
		case SetPublic, SetPrivate:
			if r.State == store.ReleaseYanked {
				return refuse()
			}
			// a subscription's extensions are not the tenant's to publish (spec 0009 phase 3)
			if cr := CredentialOf(r); c == SetPublic && cr != "" {
				b, err := tx.GetBuild(ctx, r.BuildID)
				if err != nil {
					return err
				}
				if s.MayPublish == nil || !s.MayPublish(ctx, tx, cr, b.CreatedAt) {
					if s.MayPublish != nil && s.MayPublish(ctx, tx, cr, time.Time{}) { // allows it now, but not for this build
						return fmt.Errorf("%w: the release came through credential %s before its row was made: a row made after the build "+
							"arrived allows nothing of it", ErrState, cr)
					}
					return fmt.Errorf("%w: the release came through credential %s, which does not allow public releases", ErrState, cr)
				}
			}
			if c == SetPrivate && ch.Kind == store.ChannelPassthrough {
				return fmt.Errorf("%w: a passthrough channel's releases are public", ErrState)
			}
			if c == SetPublic && r.Visibility != store.Public {
				if err := s.publicOf(ctx, tx, r); err != nil {
					return err
				}
			}
			if c == SetPublic && r.Visibility == store.Public {
				// public already: nothing changes, nothing is told (spec 0035 phase 2: a replay warns
				// nothing); making a private one private again is told
				out = r
				return nil
			}
			err = tx.SetReleaseVisibility(ctx, &r, string(c), actor)
		case Restore:
			if ch.Kind == store.ChannelPassthrough { // spec 0042: a passthrough channel takes no retention (400)
				return errNoRetention
			}
			if r.State != store.ReleaseRetired {
				return refuse()
			}
			err = tx.RestoreRelease(ctx, &r, actor)
		default:
			return fmt.Errorf("%w: unknown change %q", store.ErrInvalid, c)
		}
		if err != nil {
			return err
		}
		out = r
		kind := map[Change]audit.Kind{Yank: "release.yank", Deprecate: "release.deprecate", Activate: "release.activate",
			MakeCurrent: "release.current", SetPublic: "release.public", SetPrivate: "release.private", Restore: "release.restore"}[c]
		if err := tx.Event(ctx, ch.TenantID, a.String(), kind, releaseSubject(ch, r),
			map[string]any{"release": r.ID, "name": r.Name, "version": r.PackageVersion, "platform": r.Platform}); err != nil {
			return err
		}
		return tx.BumpReleaseVersion(ctx, ch.ID)
	})
	return out, err
}

// publicOf refuses to make a release public whose build is private, unless the build's source is
// the tenant itself (spec 0053: a release is public only if its build is; a tenant releases its own
// private build as public). A mirrored build's visibility is its upstream's current setting (a
// removed upstream's: private). A credential's or a bundle's allow_public is a ceiling the caller
// checks besides, never a way past this rule.
func (s *Service) publicOf(ctx context.Context, tx *store.Tx, r store.Release) error {
	b, err := tx.GetBuild(ctx, r.BuildID)
	if err != nil {
		return err
	}
	if b.Source == store.TenantSource(r.TenantID) {
		return nil
	}
	vis, err := buildVisibility(ctx, tx, b)
	if err != nil || vis == store.Public {
		return err
	}
	return fmt.Errorf("%w: the release's build is private (a mirror's: its upstream is private, or removed): only the tenant's own "+
		"private builds are released public", ErrState)
}

// buildVisibility is a build's visibility now (spec 0053): a mirror's is its live upstream's current
// setting (private for a removed upstream); any other build's is its own, as its arrival gave it.
func buildVisibility(ctx context.Context, tx *store.Tx, b store.Build) (string, error) {
	id, ok := strings.CutPrefix(b.Source, store.SourceUpstreamPrefix)
	if !ok {
		return b.Visibility, nil
	}
	vis, live, err := tx.UpstreamVisibility(ctx, id)
	if err != nil || !live {
		return store.Private, err
	}
	return vis, nil
}

// visibilities reads the visibility a source gives its builds now (spec 0053: a mirror's is its live
// upstream's current setting, private for a removed one; "" for another source, whose builds carry
// their own), lazily, once per source within a call.
type visibilities struct {
	st *store.Store
	m  map[string]string
}

func (s *Service) visibilities() *visibilities {
	return &visibilities{st: s.Store, m: map[string]string{}}
}

// of is a source's visibility now ("": its builds' own).
func (v *visibilities) of(ctx context.Context, source string) (string, error) {
	id, ok := strings.CutPrefix(source, store.SourceUpstreamPrefix)
	if !ok {
		return "", nil
	}
	if vis, read := v.m[source]; read {
		return vis, nil
	}
	vis, live, err := v.st.UpstreamVisibility(ctx, id)
	if err != nil {
		return "", err
	}
	if !live {
		vis = store.Private
	}
	v.m[source] = vis
	return vis, nil
}

func releaseSubject(c store.Channel, r store.Release) string {
	return "channel:" + c.Name + "/ext:" + r.Name + "/release:" + r.ID
}

// buildLocks are the locks a build's transaction takes in the tenant it arrives in, its source's
// lock: a build of the tenant's own source takes the tenant's auth lock, which removing a publisher
// key and a take-back of the source take too, so an upload in flight when its key is removed is
// refused (store.PublicationLive, on the key's id) instead of landing after the removal's purge of
// held entries (spec 0033 phase A2); an upstream's build takes the upstream's lock (spec 0053 phase
// 5b-1), which a take-back of its source takes too: no build of a version lands unseen by its
// take-back.
func buildLocks(tenantID string, b store.Build) []string {
	if b.Source == store.TenantSource(tenantID) {
		return []string{store.PublisherAuthLock(tenantID)}
	}
	if id, ok := strings.CutPrefix(b.Source, store.SourceUpstreamPrefix); ok && id != "" {
		return []string{store.Shared(store.UpstreamLock(id))} // intakes of its cells at once; a take-back's is exclusive
	}
	return nil
}

// land commits a spooled body and finds or inserts its Build, with the keys a trusted intake
// carried, placing it nowhere (spec 0033: a catalogue entry), under the intake deadline. event, when
// set, writes the arrival's event in the same transaction (inserted: the build is new). Two intakes
// of one body race on the insert: the loser finds the winner's build.
func (s *Service) land(ctx context.Context, sp *blob.Spool, it *item, event func(tx *store.Tx, b store.Build, inserted bool) error) error {
	ctx, cancel := context.WithTimeout(ctx, blob.IntakeDeadline)
	defer cancel()
	if _, err := sp.Commit(ctx); err != nil {
		return err
	}
	for try := 0; ; try++ {
		bb := it.b
		bb.Visibility, bb.Provenance = it.visibility, it.provenance
		err := s.Store.InTxLocks(ctx, buildLocks(it.tenant, bb), func(tx *store.Tx) error {
			if err := tx.PublicationLive(ctx, bb.PublisherKeyID); err != nil {
				return err
			}
			if err := tx.FindOrInsertBuild(ctx, it.tenant, &bb); err != nil {
				return err
			}
			if err := tx.SetLanded(ctx, bb.ID); err != nil {
				return err
			}
			if err := recordKeys(ctx, tx, bb, *it); err != nil {
				return err
			}
			if event != nil {
				return event(tx, bb, bb.Inserted)
			}
			return nil
		})
		if errors.Is(err, store.ErrExists) && try == 0 {
			continue
		}
		if err == nil {
			it.b = bb
		}
		return err
	}
}

// Purge deletes a yanked or retired release of a channel for good (spec 0016 phase 2, spec 0042): its
// signatures go, its slot stays taken (never refilled, its sequence number never given again), and
// its Build loses the reference, so the storage collector removes the body later. With a name, the
// release must be of that extension; a non-zero expected version must be the release's. It returns
// what was purged.
func (s *Service) Purge(ctx context.Context, a authz.Actor, tenant, channel, name, id string, expected int64) (store.Candidate, error) {
	if err := s.Authz.Allow(ctx, a, authz.VerbAdmin, authz.Resource{Tenant: tenant, Channel: channel, Package: name}); err != nil {
		return store.Candidate{}, err
	}
	if s.PurgeOff {
		return store.Candidate{}, fmt.Errorf("%w: purging is off until the server administrator sets gc.interval "+
			"(every replica then runs a version that keeps purged slots)", ErrState)
	}
	ch, err := s.Store.GetChannel(ctx, tenant, channel)
	if err != nil {
		return store.Candidate{}, err
	}
	var out store.Candidate
	err = s.Store.InTenantTx(ctx, ch.TenantID, []string{lockKey(ch.ID)}, func(tx *store.Tx) error {
		c, err := tx.GetCandidate(ctx, ch.ID, id)
		if err != nil {
			return err
		}
		if name != "" && c.Name != name {
			return fmt.Errorf("%w: release %s", store.ErrNotFound, id) // another extension's id
		}
		if expected != 0 && c.Version != expected {
			return store.ErrConflict
		}
		if c.State != store.ReleaseYanked && c.State != store.ReleaseRetired {
			return fmt.Errorf("%w: only a yanked or retired release is purged; yank it first", ErrState)
		}
		out = c
		return purgeReleaseTx(ctx, tx, a, ch, c)
	})
	return out, err
}

// purgeReleaseTx purges a release in its channel's transaction, under the channel's lock (spec 0016
// phase 2): its slot kept (store.Tx.PurgeRelease), the version's pins left without a release in their
// line gone (spec 0042), release.purge told in the channel's tenant, the channel bumped. A take-back
// of its build takes no channel lock (it bumps the holding channels in its own transaction), so on SQL
// Server the two may deadlock; the store retries the victim's transaction, which then reads what the
// other committed (spec 0053 phase 5b-1).
func purgeReleaseTx(ctx context.Context, tx *store.Tx, a authz.Actor, ch store.Channel, c store.Candidate) error {
	if err := tx.PurgeRelease(ctx, c); err != nil {
		return err
	}
	capis, err := tx.ChannelCAPIs(ctx, ch.ID)
	if err != nil {
		return err
	}
	pins, err := tx.ChannelPins(ctx, ch.ID)
	if err != nil {
		return err
	}
	pl, err := pinLines(capis, pins, func(v string) ([]store.CAPI, error) { return tx.DuckDBVersionCAPIs(ctx, v) })
	if err != nil {
		return err
	}
	dropped, err := dropPins(ctx, tx, ch.ID, c.Name, c.PackageVersion, pl, pins)
	if err != nil {
		return err
	}
	if err := tx.Event(ctx, ch.TenantID, a.String(), "release.purge", releaseSubject(ch, c.Release), purgeFields(c, dropped)); err != nil {
		return err
	}
	return tx.BumpReleaseVersion(ctx, ch.ID)
}
