package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0039 PR 2: "*" on a mirror of a kista channel.
const (
	// maxRemoteNames is the most names a run reads of a remote's -/names (kista's 500 a page); a
	// remote listing more is a problem, and the read is cut (it deletes nothing).
	maxRemoteNames = 10000
	maxNamesPages  = maxRemoteNames/500 + 1
	maxNamesPage   = 1 << 20
	// a run's count of the names its "*" keeps
	countDiscovered = "discovered"
	outcomeNames    = "names" // a problem of the discovery
)

// remoteNames is what a read of a remote's -/names got.
type remoteNames struct {
	names    []string
	complete bool // every page was read
}

// readNames reads a repository upstream's -/names, every page, with its credential.
func (s *Service) readNames(ctx context.Context, tenant string, u store.Upstream) (remoteNames, error) {
	var out remoteNames
	cred, tok, err := s.token(ctx, tenant, u)
	if err != nil {
		return out, err
	}
	base := s.prefix(u) + "/-/names"
	cursor, seen := "", map[string]bool{"": true}
	for page := 0; ; page++ {
		if page == maxNamesPages {
			return out, fmt.Errorf("the source's names run over %d pages: the rest is not read", maxNamesPages)
		}
		url := base
		if cursor != "" {
			url += "/" + cursor
		}
		var buf bytes.Buffer
		_, tok, err = s.getPage(ctx, cred, tok, url, "", maxNamesPage, &buf)
		switch {
		case errors.Is(err, egress.ErrNotFound):
			return out, errNotKista
		case err != nil:
			return out, err
		}
		var ans struct {
			API   *int      `json:"api"`
			Names *[]string `json:"names"`
			Next  string    `json:"next"`
		}
		if json.Unmarshal(buf.Bytes(), &ans) != nil || ans.API == nil || ans.Names == nil {
			return out, errNotKista
		}
		if *ans.API > 1 { // spec 0046: checked as a guard, before anything of the answer is kept
			return remoteNames{}, errNewerAPI
		}
		out.names = append(out.names, *ans.Names...)
		if len(out.names) > maxRemoteNames {
			out.names = out.names[:maxRemoteNames]
			return out, fmt.Errorf("the source lists over %d names: the rest is not read", maxRemoteNames)
		}
		if ans.Next == "" {
			out.complete = true
			return out, nil
		}
		if len(*ans.Names) == 0 {
			return out, errors.New("the source pages its names on past an empty page")
		}
		if seen[ans.Next] || !cursorRe.MatchString(ans.Next) {
			return out, errors.New("the source's names page to a cursor that is not one")
		}
		seen[ans.Next] = true
		cursor = ans.Next
	}
}

// discover reads a "*" mirror's names from its kista remote and keeps those its "*" takes (spec
// 0039): a name that passes a pull-through "*"'s checks (the grammar, not an alias) and that no other
// upstream of the home channel lists or discovered first (until spec 0053 phase 4d); a name another
// source of the tenant holds is kept (spec 0053 phase 4b: each channel's rule decides); at most
// MaxDiscoveredNames, by name. Only a complete listing within the cap removes names absent from it.
// A name newly kept succeeds a removed upstream's rule of it in the home channel (spec 0031, until
// spec 0053 phase 5a). A change renews the tenant's snapshots. It answers the upstream as it is then.
func (s *Service) discover(ctx context.Context, a authz.Actor, tenant string, u store.Upstream, res *Result) (store.Upstream, error) {
	problem := func(detail string) {
		if len(res.Problems) < maxProblems {
			res.Problems = append(res.Problems, CellNote{Outcome: outcomeNames, Detail: detail})
		}
	}
	got, rerr := s.readNames(ctx, tenant, u)
	if errors.Is(rerr, errNewerAPI) { // spec 0046: the run fails; no name is read or removed
		return u, fmt.Errorf("%w: %w", errFailed, rerr)
	}
	if rerr != nil {
		problem(rerr.Error())
		if len(got.names) == 0 {
			return u, nil
		}
	}
	var names []string
	var over, room int
	err := s.Store.InTenantTx(ctx, u.TenantID, homeLocks(u), func(tx *store.Tx) error {
		cur, err := tx.GetUpstreamByID(ctx, u.ID)
		if err != nil {
			return err
		}
		if !cur.AnyMirror() { // "*" removed meanwhile
			u = cur
			return nil
		}
		// TODO(spec 0053 phase 4d): names another upstream of the home channel lists, with the home channel
		listed, found, err := tx.ChannelNames(ctx, cur.ChannelID, cur.ID)
		if err != nil {
			return err
		}
		// spec 0053 phase 4b: a name another source of the tenant holds is kept too: a follow takes any
		// name, and a channel's rule decides
		names, over = nil, 0
		taken := map[string]bool{}
		for _, n := range got.names {
			if taken[n] || release.ValidName(n) != nil || !release.AnyTakes(pkgtype.DuckDBExtension, n) ||
				listed[n] || found[n] || slices.ContainsFunc(cur.Entries, func(e store.UpstreamEntry) bool { return e.Name == n }) {
				continue
			}
			taken[n] = true
			names = append(names, n)
		}
		slices.Sort(names)
		room, err = tx.DiscoveryRoom(ctx, cur)
		if err != nil {
			return err
		}
		if res.DryRun {
			over = max(0, len(names)-room)
			u = cur
			return nil
		}
		changed, n, err := tx.SetUpstreamNames(ctx, cur, names, rerr == nil && got.complete, room)
		over = n
		if err != nil || !changed {
			u = cur
			return err
		}
		if u, err = tx.GetUpstreamByID(ctx, cur.ID); err != nil {
			return err
		}
		var kept []string // the names it discovered now: each may succeed a removed upstream (spec 0031)
		for _, n := range u.Discovered {
			if !slices.Contains(cur.Discovered, n) {
				kept = append(kept, n)
			}
		}
		if err := succeed(ctx, tx, a, u, kept); err != nil {
			return err
		}
		return bumpTenant(ctx, tx, cur.TenantID)
	})
	if err != nil {
		return u, err
	}
	if over > 0 {
		problem(fmt.Sprintf("%d names the source lists are past what \"*\" keeps (%d: at most %d, and the matrix's caps)", over, room, store.MaxDiscoveredNames))
	}
	res.Counts[countDiscovered] = len(u.Discovered)
	return u, nil
}
