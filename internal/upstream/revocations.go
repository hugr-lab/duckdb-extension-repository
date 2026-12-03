package upstream

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0039: revocations from a kista remote.
const (
	// maxRevocationRows is the most rows a pass reads (and a bundle carries): more is a problem, and
	// the rest is not read.
	maxRevocationRows = 10000
	// maxRevocationPages is the most pages a read asks for: maxRevocationRows at kista's 1,000 a page,
	// and one more to learn there are more.
	maxRevocationPages = maxRevocationRows/1000 + 1
	// maxRevocationsPage bounds one page's answer (1,000 rows of short fields).
	maxRevocationsPage = 4 << 20
	// a run's counts of the pass
	countRevoked         = "revoked"           // revocations applied
	countRevokedOnSource = "revoked_on_source" // stored, the switch off: shown, not applied
	// countUnknownState counts the source's revocations of this upstream's builds in a state this
	// kista does not know, taken as yanks (spec 0046): the source is newer
	countUnknownState  = "revocations_unknown"
	outcomeRevocations = "revocations" // a problem of the pass itself
)

// errNewerAPI is a dash route (-/revocations, -/names) answering an api above 1 (spec 0046): wire
// major 1 is frozen at "api": 1 and a next major is a new route, so this is not read as 1. The run
// fails, reads nothing and forgets nothing.
var errNewerAPI = errors.New("the source's routes answer an api newer than this kista reads (1): upgrade this kista")

// unknownStateRE is a revocation state's word as it may be shown: a later release's state.
var unknownStateRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,15}$`)

// SourceAhead is what an upstream's last run met of a source newer than this kista (spec 0046), for
// the administrators' view: its dash routes answered an api this kista does not read, or it listed
// revocations in a state this kista does not know (taken as yanks).
type SourceAhead struct {
	API                bool `json:"api,omitempty"`
	RevocationsUnknown int  `json:"revocations_unknown,omitempty"`
}

// AheadOf reads SourceAhead from an upstream's last run; ok is false when there is none.
func AheadOf(lastRun string) (SourceAhead, bool) {
	var r Result
	if lastRun == "" || json.Unmarshal([]byte(lastRun), &r) != nil {
		return SourceAhead{}, false
	}
	if r.Ahead == nil {
		return SourceAhead{}, false
	}
	return *r.Ahead, true
}

// OlderThanSource says, from an upstream's last run, that this kista is older than its source
// (spec 0046), or nothing.
func OlderThanSource(lastRun string) string {
	a, _ := AheadOf(lastRun)
	switch {
	case a.API:
		return "This kista is older than its source: its revocations and names are not read until an upgrade."
	case a.RevocationsUnknown > 0:
		return fmt.Sprintf("This kista is older than its source: %d revocations in a state it does not know are taken as yanks.",
			a.RevocationsUnknown)
	}
	return ""
}

// remoteRevocations is what a pass read of a remote's -/revocations route.
type remoteRevocations struct {
	kista       bool   // the remote answered kista's shape
	notModified bool   // the first page answered 304: nothing more was read
	etag        string // the first page's
	complete    bool   // every page was read, within maxRevocationRows
	rows        []release.RevokedRow
}

// errNotKista is a remote whose -/revocations is a missing path, or answers another shape.
var errNotKista = errors.New("the source answers no revocations: not a kista, suspended or gone")

// readRevocations reads a repository upstream's -/revocations, every page, with its credential; the
// first page is conditional on etag. A 429 or 503 with a short Retry-After is pacing (spec 0032's).
func (s *Service) readRevocations(ctx context.Context, tenant string, u store.Upstream, etag string) (remoteRevocations, error) {
	var out remoteRevocations
	cred, tok, err := s.token(ctx, tenant, u)
	if err != nil {
		return out, err
	}
	base := s.prefix(u) + "/-/revocations"
	cursor, seen := "", map[string]bool{"": true}
	for page := 0; ; page++ {
		if page == maxRevocationPages {
			return out, fmt.Errorf("the source's revocations run over %d pages: the rest is not read", maxRevocationPages)
		}
		url := base
		if cursor != "" {
			url += "/" + cursor
		}
		cond := ""
		if page == 0 {
			cond = etag
		}
		var buf bytes.Buffer
		var d egress.Download
		d, tok, err = s.getPage(ctx, cred, tok, url, cond, maxRevocationsPage, &buf)
		switch {
		case errors.Is(err, egress.ErrNotFound):
			return out, errNotKista
		case err != nil:
			return out, err
		case d.NotModified && cond == "":
			return out, errors.New("a 304 to a request that was not conditional")
		case d.NotModified:
			out.kista, out.notModified, out.etag = true, true, etag
			return out, nil
		}
		var ans struct {
			API  *int                  `json:"api"`
			Rows *[]release.RevokedRow `json:"rows"`
			Next string                `json:"next"`
		}
		if json.Unmarshal(buf.Bytes(), &ans) != nil || ans.API == nil || ans.Rows == nil {
			return out, errNotKista
		}
		if *ans.API > 1 { // spec 0046: checked as a guard, before anything of the answer is kept
			return remoteRevocations{}, errNewerAPI
		}
		out.kista = true
		if page == 0 {
			out.etag = d.ETag
		}
		out.rows = append(out.rows, *ans.Rows...)
		if len(out.rows) > maxRevocationRows {
			out.rows = out.rows[:maxRevocationRows]
			return out, fmt.Errorf("the source lists over %d revocations: the rest is not read", maxRevocationRows)
		}
		if ans.Next == "" {
			out.complete = true
			return out, nil
		}
		if len(*ans.Rows) == 0 {
			return out, errors.New("the source's revocations page on from an empty page")
		}
		// each page moves on: a cursor seen in this read already is a loop
		if seen[ans.Next] || !cursorRe.MatchString(ans.Next) {
			return out, errors.New("the source's revocations page to a cursor that is not one")
		}
		seen[ans.Next] = true
		cursor = ans.Next
	}
}

var cursorRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,512}$`)

// getPage fetches one page of at most limit bytes into w: a 401 forgets the token once (as download does), a 429 or 503
// with a short Retry-After is asked again.
func (s *Service) getPage(ctx context.Context, cred *credential.Credential, tok, url, etag string, limit int64, w *bytes.Buffer) (egress.Download, string, error) {
	timeout := s.Config.FetchTimeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	o := egress.DownloadOptions{ETag: etag, MaxBytes: limit, Timeout: timeout, MinRate: 1}
	refreshed := false
	for attempt := 0; ; attempt++ {
		w.Reset()
		if cred != nil {
			o.Header = http.Header{"Authorization": {"Bearer " + tok}}
		}
		d, err := s.Fetch.Download(ctx, url, o, w)
		var ae *egress.AuthError
		if cred != nil && !refreshed && errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
			refreshed = true
			cred.Invalidate(tok)
			if tok, err = cred.Token(ctx); err != nil {
				return d, tok, err
			}
			continue
		}
		var re *egress.RetryError
		if !errors.As(err, &re) || !re.Given || re.After > maxRetryAfter || attempt >= fetchRetries {
			return d, tok, err
		}
		select {
		case <-ctx.Done():
			return d, tok, ctx.Err()
		case <-time.After(re.After):
		}
	}
}

// revocationPass is a mirror's revocation pass (spec 0039), first in each run whatever follows: it
// reads the remote's revocations, matches them by build to this upstream's builds and stores them,
// then applies those due when the switch is on (counted and summed up in one problem when it is
// off). Its failures are the run's problems; the run goes on. A dry run only reads: it stores,
// applies and counts nothing. The one error it returns fails the run: a source answering a newer
// api (spec 0046), of which nothing is read, stored or forgotten.
func (s *Service) revocationPass(ctx context.Context, sc store.ServeChannel, u store.Upstream, a authz.Actor, res *Result) error {
	if u.Kind != store.UpstreamRepo || u.Mode != store.ModeMirror {
		return nil
	}
	problem := func(name, platform, detail string) {
		if len(res.Problems) < maxProblems {
			res.Problems = append(res.Problems, CellNote{Platform: platform, Name: name, Outcome: outcomeRevocations, Detail: detail})
		}
	}
	etag := u.RevocationsETag
	got, err := s.readRevocations(ctx, sc.Tenant.Name, u, etag)
	var ae *egress.AuthError
	switch {
	case errors.Is(err, errNewerAPI):
		return fmt.Errorf("%w: %w", errFailed, err)
	case errors.Is(err, credential.ErrClient):
		// a tenant's credential in its own words (spec 0049), never as kista's own client
		problem("", "", cmp.Or(failureDetail(err), "the identity provider refuses kista's own client"))
		return nil
	case errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden) && !u.Revocations && !u.RemoteKista &&
		!u.AnyMirror():
		return nil // a remote that refuses the route is no kista known to this upstream: nothing to say every run
	case errors.Is(err, errNotKista):
		// kept: a suspended or unreachable kista is still the one switched on, or whose names "*" takes
		if u.Revocations || u.AnyMirror() {
			problem("", "", err.Error())
		} else if u.RemoteKista && !res.DryRun {
			if err := s.Store.InTenantTx(ctx, u.TenantID, nil, func(tx *store.Tx) error { return tx.SetUpstreamRemote(ctx, u.ID, false, "") }); err != nil {
				problem("", "", err.Error())
			}
		}
		return nil
	case err != nil && !got.kista:
		problem("", "", "reading the source's revocations: "+err.Error())
		return nil
	case err != nil: // cut over a cap: what was read is stored, nothing unlisted is forgotten
		problem("", "", err.Error())
	}
	if res.DryRun {
		return nil
	}
	builds, err := s.Store.UpstreamBuilds(ctx, u.TenantID, u.ID)
	if err != nil {
		problem("", "", err.Error())
		return nil
	}
	if !got.notModified {
		if err := s.storeRevocations(ctx, u, builds, got, res); err != nil {
			problem("", "", "storing the source's revocations: "+err.Error())
			return nil
		}
	} else if err := s.Store.InTenantTx(ctx, u.TenantID, nil, func(tx *store.Tx) error {
		return tx.SetUpstreamRemote(ctx, u.ID, true, got.etag)
	}); err != nil {
		problem("", "", err.Error())
		return nil
	}
	res.reached = got.complete || got.notModified // a cut read says nothing of the rows it did not reach
	s.applyRevocations(ctx, u, a, res, problem)
	return nil
}

// storeRevocations stores the rows matching this upstream's builds (state and reason as last seen).
// A stored row the remote no longer lists (after a complete read) or whose build is gone is
// forgotten: deleted when nothing was applied or lifted of it, otherwise kept, unlisted, so it is
// still lifted and a remote dropping it for a run undoes no lift. A row in a state this kista does
// not know (spec 0046: a later release's) is a yank, the source's word before its reason: it never
// lowers a stored stronger state, and it is listed, so it forgets nothing; once this kista is
// upgraded the same row arrives with its real state and applies by the usual precedence. A run and
// a bundle's import share this.
func (s *Service) storeRevocations(ctx context.Context, u store.Upstream, builds map[[4]string]string, got remoteRevocations, res *Result) error {
	stored, err := s.Store.UpstreamRevocations(ctx, u.ID)
	if err != nil {
		return err
	}
	ids := map[string]bool{}
	for _, id := range builds {
		ids[id] = true
	}
	held := map[string]store.UpstreamRevocation{}
	for _, r := range stored {
		held[r.BuildID] = r
	}
	listed := map[string]bool{}
	unknown := 0
	err = s.Store.InTenantTx(ctx, u.TenantID, nil, func(tx *store.Tx) error {
		clear(listed) // the transaction may run again
		unknown = 0
		for _, row := range got.rows {
			if !bodyHashRe.MatchString(row.BodyHash) {
				continue
			}
			id, ok := builds[[4]string{row.Name, row.Version, row.Platform, row.BodyHash}]
			if !ok || listed[id] {
				continue // nothing revoked ahead of time; a row listed twice taken once
			}
			listed[id] = true
			state, reason := row.State, store.CleanReason(row.Reason)
			if store.RevocationRank(state) == 0 {
				unknown++
				state, reason = store.RevokeYanked, unknownReason(row.State, reason)
				// a stored stronger state is kept while the source still listed the row; one it had
				// dropped is not brought back by a state this kista cannot read
				if cur, ok := held[id]; ok && cur.UnlistedAt.IsZero() && store.RevocationRank(cur.State) > store.RevocationRank(state) {
					state, reason = cur.State, cur.Reason
				}
			}
			if err := tx.PutUpstreamRevocation(ctx, store.UpstreamRevocation{UpstreamID: u.ID, BuildID: id, TenantID: u.TenantID,
				BodyHash: row.BodyHash, Name: row.Name, PackageVersion: row.Version, Platform: row.Platform, State: state,
				Reason: reason}); err != nil {
				return err
			}
		}
		for _, r := range stored {
			if !ids[r.BuildID] || got.complete && !listed[r.BuildID] {
				if err := tx.ForgetUpstreamRevocation(ctx, r); err != nil {
					return err
				}
			}
		}
		if u.Mode != store.ModeMirror { // a bundle's rows: no remote read
			return nil
		}
		etag := ""
		// a cut read is read again whole next time; so is one with a state this kista does not know
		// (spec 0046): once upgraded, it must read the row's real state, not be answered 304
		if got.complete && unknown == 0 {
			etag = got.etag
		}
		return tx.SetUpstreamRemote(ctx, u.ID, true, etag)
	})
	if err == nil && unknown > 0 {
		res.Counts[countUnknownState] = unknown
	}
	return err
}

// unknownReason is the reason stored for a row in a state this kista does not know: the source's
// word (or the fixed label unknown) before the source's cleaned reason, which is cut so that the
// word is never lost to the reason's bound.
func unknownReason(state, cleaned string) string {
	word := "unknown"
	if unknownStateRE.MatchString(state) {
		word = state
	}
	if cleaned == "" {
		return word
	}
	room := store.MaxRevocationReason - len(word) - len(": ")
	for len(cleaned) > room {
		_, size := utf8.DecodeLastRuneInString(cleaned)
		cleaned = cleaned[:len(cleaned)-size]
	}
	return word + ": " + cleaned
}

var bodyHashRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// blockBatch is how many due withdrawals and blocks one transaction applies (each transaction locks
// every channel of the tenant).
const blockBatch = 100

// applyRevocations applies an upstream's stored revocations that are due (spec 0039), or, the switch
// off, counts them and says so in one problem (the cells' problems keep their room). Yanks are
// applied one by one (the home channel's lock); withdrawals and blocks in batches, each one
// transaction under every channel's lock.
func (s *Service) applyRevocations(ctx context.Context, u store.Upstream, a authz.Actor, res *Result, problem func(name, platform, detail string)) {
	stored, err := s.Store.UpstreamRevocations(ctx, u.ID)
	if err != nil {
		problem("", "", err.Error())
		return
	}
	off := 0
	var blocks []store.UpstreamRevocation
	for _, r := range stored {
		switch {
		case !r.Due():
		case !u.Revocations:
			off++
		case r.State != store.RevokeYanked:
			blocks = append(blocks, r)
		default:
			_, done, err := s.Releases.UpstreamYank(ctx, a, u.TenantID, u.ID, u.ChannelID, r.BuildID, r.BodyHash, revocationHooks(ctx, u, a, r))
			if err != nil {
				problem(r.Name, r.Platform, "applying the source's revocation: "+err.Error())
			} else if done {
				res.Counts[countRevoked]++
			}
		}
	}
	for chunk := range slices.Chunk(blocks, blockBatch) {
		items := make([]release.UpstreamBlockItem, len(chunk))
		for i, r := range chunk {
			items[i] = release.UpstreamBlockItem{Hash: r.BodyHash, State: r.State, Reason: r.Reason, RevocationHooks: revocationHooks(ctx, u, a, r)}
		}
		done, err := s.Releases.UpstreamBlocks(ctx, a, u.TenantID, u.ID, items)
		if err != nil {
			problem("", "", fmt.Sprintf("applying %d of the source's withdrawals and blocks: %v", len(chunk), err))
			continue
		}
		for _, d := range done {
			if d {
				res.Counts[countRevoked]++
			}
		}
	}
	if off > 0 {
		res.Counts[countRevokedOnSource] += off
		problem("", "", fmt.Sprintf("%d of the source's revocations of this upstream's builds are not applied: its revocations are switched off", off))
	}
}

// revocationHooks are one stored revocation's steps in the transaction applying it: under the
// tenant's upstream lock (so a lift and an apply never interleave) the row is read again and applied
// only while still due, then marked applied, with its event.
func revocationHooks(ctx context.Context, u store.Upstream, a authz.Actor, r store.UpstreamRevocation) release.RevocationHooks {
	action := "blocked"
	if r.State == store.RevokeYanked {
		action = "yanked"
	}
	return release.RevocationHooks{
		Check: func(tx *store.Tx) (bool, error) {
			cur, err := tx.GetUpstreamRevocation(ctx, u.ID, r.BuildID)
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			if err != nil || !cur.Due() || cur.State != r.State {
				return false, err // changed meanwhile: the next run applies what it is now
			}
			return true, nil
		},
		Done: func(tx *store.Tx, n int) error {
			if err := tx.MarkRevocationApplied(ctx, u.ID, r.BuildID, r.State); err != nil {
				return err
			}
			return tx.Event(ctx, u.TenantID, a.String(), "upstream.revocation", "upstream:"+u.Name, map[string]any{"upstream": u.Name,
				"upstream_id": u.ID, "name": r.Name, "version": r.PackageVersion, "platform": r.Platform, "body_hash": r.BodyHash,
				"action": action, "state": r.State, "reason": r.Reason, "yanked": n})
		},
	}
}

// importRevocations takes a bundle source's revocations into a bundle-mode upstream (spec 0039):
// matched by build among its own builds and stored as a pass stores rows, never forgetting one
// (absence is no signal in a bundle), then, at every import, the stored ones due are applied when its
// switch is on (a switch turned on since the last bundle applies what is stored).
func (s *Service) importRevocations(ctx context.Context, t store.Tenant, tg *target) {
	res := &tg.res
	problem := func(name, platform, detail string) {
		if len(res.Problems) < maxProblems {
			res.Problems = append(res.Problems, CellNote{Platform: platform, Name: name, Outcome: outcomeRevocations, Detail: detail})
		}
	}
	if len(tg.src.Revocations) > 0 {
		builds, err := s.Store.UpstreamBuilds(ctx, tg.u.TenantID, tg.u.ID)
		if err != nil {
			problem("", "", err.Error())
			return
		}
		got := remoteRevocations{kista: true}
		for _, r := range tg.src.Revocations {
			got.rows = append(got.rows, release.RevokedRow{Name: r.Name, Version: r.Version, Platform: r.Platform, BodyHash: r.BodyHash,
				State: r.State, Reason: r.Reason})
		}
		if err := s.storeRevocations(ctx, tg.u, builds, got, res); err != nil {
			problem("", "", "storing the bundle's revocations: "+err.Error())
			return
		}
		res.reached = true
	}
	a := authz.Actor{Kind: authz.ActorSystem, ID: "upstream:" + t.Name + "/" + tg.u.Name}
	s.applyRevocations(ctx, tg.u, a, res, problem)
}

// SetRevocations switches applying the remote's revocations on or off (spec 0039; expected: the
// upstream's version, 0 for any): a repository mirror whose remote is a kista (read now when it is
// not known yet), or a bundle-mode upstream. Switching on applies the stored revocations at the next
// run, which it makes due.
func (s *Service) SetRevocations(ctx context.Context, a authz.Actor, tenant, name string, on bool, expected int64) (store.Upstream, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return store.Upstream{}, err
	}
	u, err := s.Get(ctx, a, tenant, name)
	if err != nil {
		return u, err
	}
	kista := u.RemoteKista
	if on && !kista && u.Mode != store.ModeBundle {
		if kista, err = s.probeKista(ctx, tenant, u); err != nil {
			return u, err
		}
	}
	err = s.Store.InTenantTxForUpdate(ctx, t.ID, []string{store.TenantUpstreamLock(t.ID)}, func(tx *store.Tx) error {
		if u, err = tx.GetUpstream(ctx, t.ID, name); err != nil {
			return err
		}
		if expected != 0 && expected != u.Version {
			return store.ErrConflict
		}
		if on {
			if err := revocationsAllowed(u, kista); err != nil {
				return err
			}
			if kista && !u.RemoteKista {
				if err := tx.SetUpstreamRemote(ctx, u.ID, true, u.RevocationsETag); err != nil {
					return err
				}
			}
		}
		if u.Revocations == on {
			return nil
		}
		if err := tx.SetUpstreamRevocations(ctx, &u, on, 0); err != nil {
			return err
		}
		pending := 0
		stored, err := tx.UpstreamRevocations(ctx, u.ID)
		if err != nil {
			return err
		}
		for _, r := range stored {
			if r.Due() {
				pending++
			}
		}
		if on && u.Mode == store.ModeMirror {
			if err := tx.MakeDue(ctx, u.ID, ""); err != nil {
				return err
			}
		}
		return tx.Event(ctx, t.ID, a.String(), "upstream.revocations", "upstream:"+u.Name,
			map[string]any{"upstream": u.Name, "upstream_id": u.ID, "revocations": on, "pending": pending})
	})
	if err != nil {
		return store.Upstream{}, err
	}
	return s.Get(ctx, a, tenant, name)
}

// revocationsAllowed refuses the switch on an upstream that cannot apply revocations (spec 0039): a
// repository mirror whose remote is a kista, or a bundle-mode upstream, takes it.
func revocationsAllowed(u store.Upstream, kista bool) error {
	switch {
	case u.Mode == store.ModeBundle:
		return nil
	case u.Kind != store.UpstreamRepo || u.Mode != store.ModeMirror:
		return fmt.Errorf("%w: revocations are applied by a repository mirror of a kista, or a bundle-mode upstream", store.ErrInvalid)
	case !kista:
		return fmt.Errorf("%w: the source is not a kista (its -/revocations answers no revocations)", store.ErrInvalid)
	}
	return nil
}

// probeKista reads a repository upstream's -/revocations once: whether its remote is a kista. A
// failure to read it is ErrSourceFetch (the API's 400 still).
func (s *Service) probeKista(ctx context.Context, tenant string, u store.Upstream) (bool, error) {
	if u.Kind != store.UpstreamRepo || u.Mode == store.ModeBundle {
		return false, nil
	}
	got, err := s.readRevocations(ctx, tenant, u, "")
	switch {
	case errors.Is(err, errNotKista):
		return false, nil
	case err != nil && !got.kista:
		return false, fmt.Errorf("%w: %w: reading the source's revocations: %w", ErrSourceFetch, store.ErrInvalid, err)
	}
	return true, nil
}

// RevocationsOf lists an upstream's stored revocations, with what was applied and lifted.
func (s *Service) RevocationsOf(ctx context.Context, a authz.Actor, tenant, name string) ([]store.UpstreamRevocation, error) {
	u, err := s.Get(ctx, a, tenant, name)
	if err != nil {
		return nil, err
	}
	return s.Store.UpstreamRevocations(ctx, u.ID)
}

// LiftRevocation lifts an upstream's revocation of a build (spec 0039; expected: the upstream's
// version, 0 for any): its block of the body, if any, is removed and what it yanked is restored. The
// stored row is marked lifted at the stronger of its stored and applied states, so the pass applies
// it again only when the remote's state becomes stronger still. A row nothing applied of is left to
// lift (never applied, or lifted already) is ErrNotLiftable. The mark, the restore, the upstream's
// version and the event are one transaction, under the tenant's upstream lock (a run's apply waits).
// A tenant administrator's.
func (s *Service) LiftRevocation(ctx context.Context, a authz.Actor, tenant, name, buildID string, expected int64) (int, error) {
	t, err := s.tenant(ctx, a, tenant)
	if err != nil {
		return 0, err
	}
	u, err := s.Get(ctx, a, tenant, name)
	if err != nil {
		return 0, err
	}
	var r store.UpstreamRevocation
	var state string
	n, _, err := s.Releases.LiftUpstream(ctx, a, t.ID, u.ID, buildID, release.RevocationHooks{
		Check: func(tx *store.Tx) (bool, error) {
			var err error
			if u, err = tx.GetUpstream(ctx, t.ID, name); err != nil {
				return false, err
			}
			if expected != 0 && expected != u.Version {
				return false, store.ErrConflict
			}
			if r, err = tx.GetUpstreamRevocation(ctx, u.ID, buildID); err != nil {
				return false, err
			}
			if !r.Liftable() {
				return false, ErrNotLiftable
			}
			state = r.AppliedState
			if store.RevocationRank(r.State) > store.RevocationRank(state) {
				state = r.State
			}
			if err := tx.MarkRevocationLifted(ctx, u.ID, buildID, state); err != nil {
				return false, err
			}
			return true, tx.BumpUpstream(ctx, &u)
		},
		Done: func(tx *store.Tx, n int) error {
			return tx.Event(ctx, t.ID, a.String(), "upstream.revocation.lift", "upstream:"+u.Name, map[string]any{"upstream": u.Name,
				"upstream_id": u.ID, "build": buildID, "body_hash": r.BodyHash, "state": state, "restored": n})
		},
	})
	return n, err
}
