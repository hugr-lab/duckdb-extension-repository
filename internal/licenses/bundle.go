package licenses

import (
	"context"
	"errors"
	"slices"

	"github.com/hugr-lab/duckdb-extension-repository/internal/license"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Rules a bundle's licence is refused by, besides the relay's and the token's (spec 0021).
const (
	RuleOff      = "off"             // licensing is off at the site
	RuleNoTarget = "no_target"       // no bundle-mode upstream of the source took the bundle
	RuleHolder   = "holder_mismatch" // not of the holder the plan named (spec 0021)
)

// Exportable lists the licences of a package type a tenant serves that a bundle may carry (spec
// 0021; spec 0034: a bundle's sources are of one type each), by name: of each entry the one the
// tenant serves (spec 0053 phase 5b-3: its own row while it counts, else the server row; counts: in
// force, its key not refused and live for its entry, spec 0035), when it is valid or in grace and of
// holder when one is named (never another candidate in its place). tenantID "" is the server's view
// (spec 0053 phase 5b-6: an export of an upstream's source): the server rows, counted server-wide.
// Off, none.
func (s *Service) Exportable(ctx context.Context, tenantID, packageType, holder string) ([]store.License, error) {
	if !s.Enabled {
		return nil, ErrOff
	}
	ls, err := s.Store.ListLicenses(ctx, tenantID, packageType)
	if err != nil {
		return nil, err
	}
	now := s.Store.Now()
	var out []store.License
	err = s.Store.InTxLocks(ctx, nil, func(tx *store.Tx) error {
		out = nil
		for _, cands := range entries(ls) {
			l, ok, err := s.served(ctx, tx, tenantID, cands)
			if err != nil {
				return err
			}
			if !ok || holder != "" && l.HolderID != holder {
				continue
			}
			if t, err := license.Parse(l.Token); err != nil || t.StatusAt(now) != license.Valid && t.StatusAt(now) != license.Grace {
				continue
			}
			out = append(out, l)
		}
		return nil
	})
	return out, err
}

// BundleLicense is a licence a bundle carries, read once however many of its sources carry it, with
// the bundle-mode upstreams of those sources the import fills, in the import's order.
type BundleLicense struct {
	Name, Token string
	Upstreams   []store.Upstream
}

// ApplyBundle stores the licences a bundle carries (spec 0021), in one transaction, as server rows
// (spec 0053 phase 5b-3: every tenant whose channel serves the entry serves them, a tenant's own row,
// an administrator's import, winning there; phase 5b-6: the import is the server's). Each goes into
// the entry of every one of its upstreams that supplies its name (spec 0035), verified there with
// that entry's live keys, read server-wide (store.Tx.ServerLicenseKeys), and, when holder is named, of
// that holder; spec 0012's relay rules apply per entry. The counts (stored, replaced, unchanged,
// refused) are per target. Nothing is removed: a bundle may be partial. A dry run stores nothing and
// counts. The result's Error is a failure that stored nothing.
func (s *Service) ApplyBundle(ctx context.Context, actor, holder string, ls []BundleLicense, dryRun bool) Result {
	res := Result{Counts: map[string]int{"received": len(ls)}}
	type item struct {
		BundleLicense
		tok *license.Token
	}
	var ok []item
	for _, bl := range ls {
		if !s.Enabled {
			res.refuse(bl.Name, "", RuleOff, ErrOff.Error())
			continue
		}
		tok, err := s.parse(bl.Token)
		if err != nil {
			rule := "not_in_force"
			var le *license.Error
			if errors.As(err, &le) {
				rule = le.Rule
			}
			id := ""
			if p, perr := license.Parse(bl.Token); perr == nil {
				id = p.ID
			}
			res.refuse(bl.Name, id, rule, err.Error())
			continue
		}
		switch {
		case tok.Extension != bl.Name:
			res.refuse(bl.Name, tok.ID, license.RuleExtMismatch, "the licence is of "+tok.Extension+", carried as "+bl.Name)
		case holder != "" && tok.HolderID != holder:
			res.refuse(bl.Name, tok.ID, RuleHolder, "the licence's holder is "+tok.HolderID+", the plan expects "+holder)
		case len(bl.Upstreams) == 0:
			res.refuse(bl.Name, tok.ID, RuleNoTarget, "no bundle-mode upstream of the source took this bundle")
		default:
			ok = append(ok, item{bl, tok})
		}
	}
	if len(ok) == 0 {
		return res
	}
	// the entries' server licence locks, of every upstream a licence may go into, in one order, and
	// their labels
	var locks, entries []string
	for _, it := range ok {
		for _, u := range it.Upstreams {
			entries = append(entries, store.UpstreamSource(u.ID))
			locks = append(locks, store.ServerLicenseLock(store.UpstreamSource(u.ID)))
		}
	}
	lb, err := s.labels(ctx, entries...)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	// the transaction may run again: its counts reach res only once it holds
	var counts map[string]int
	var per map[string]map[string]int // by target
	var refused []Refusal
	slices.Sort(locks)
	err = s.Store.InTxLocks(ctx, slices.Compact(locks), func(tx *store.Tx) error {
		counts, per, refused = map[string]int{}, map[string]map[string]int{}, nil
		for _, it := range ok {
			name := it.Name
			// spec 0035: every upstream of the licence's sources, as it is now, that supplies the name
			// takes it into its own entry, each checked as a relayed licence is
			var targets []store.Upstream
			var types []string
			for _, cand := range it.Upstreams {
				if slices.ContainsFunc(targets, func(u store.Upstream) bool { return u.ID == cand.ID }) {
					continue
				}
				cur, err := tx.GetUpstreamByID(ctx, cand.ID)
				if errors.Is(err, store.ErrNotFound) {
					continue
				}
				if err != nil {
					return err
				}
				if cur.Mode != store.ModeBundle || cur.State != store.UpstreamActive {
					continue
				}
				// spec 0034: the upstream's type, DuckDB extensions (spec 0053 phase 4d: no home channel)
				supplied, err := tx.SuppliedBy(ctx, cur, pkgtype.DuckDBExtension, name)
				if err != nil {
					return err
				}
				if supplied {
					targets, types = append(targets, cur), append(types, pkgtype.DuckDBExtension)
				}
			}
			if len(targets) == 0 {
				refused = append(refused, Refusal{Name: name, ID: it.tok.ID, Rule: "not_supplied",
					Reason: "no bundle-mode upstream of the source supplies a release of " + name + " here"})
				continue
			}
			for i, u := range targets {
				typ, src := types[i], store.UpstreamSource(u.ID)
				// the counts are per target: in all, and the target's own
				if per[u.Name] == nil {
					per[u.Name] = map[string]int{}
				}
				count := func(k string) { counts[k]++; per[u.Name][k]++ }
				refuse := func(r Refusal) { refused = append(refused, r); per[u.Name]["refused"]++ }
				// the live keys of the upstream's own entry verify it (spec 0021; spec 0035)
				if err := s.verifyServer(ctx, tx, typ, src, it.tok, lb.of(src)); err != nil {
					if r := refusal(err, it.tok); r != nil {
						refuse(*r)
						continue
					}
					return err
				}
				l := record(it.tok, "", typ, it.Token, actor)
				l.Entry = src
				old, err := tx.GetLicense(ctx, "", typ, name, src)
				switch {
				case errors.Is(err, store.ErrNotFound):
					old = store.License{}
				case err != nil:
					return err
				case old.Token == it.Token:
					count("unchanged")
					continue
				}
				// spec 0037: never older than the server row its entry holds (a bundle imported again)
				if err := s.older(ctx, tx, lb, l); err != nil {
					if r := refusal(err, it.tok); r != nil {
						refuse(*r)
						continue
					}
					return err
				}
				switch {
				case old.Version == 0:
				case replaces(old, l, s.Store.Now().Unix(), s.deadKey(ctx, tx, old)):
					l.Visibility = old.Visibility
				default:
					refuse(Refusal{Name: name, ID: it.tok.ID, Rule: "superseded",
						Reason: "the licence stored for " + name + " from " + lb.of(src) + " stays: it is newer or lasts longer"})
					continue
				}
				if !dryRun {
					if err := tx.PutLicense(ctx, &l, old.Version); err != nil {
						return err
					}
				}
				if old.Version == 0 {
					count("stored")
				} else {
					count("replaced")
				}
			}
		}
		return nil
	})
	if err != nil {
		res.Error = err.Error()
		return res
	}
	for k, v := range counts {
		res.Counts[k] += v
	}
	for _, r := range refused {
		res.refuse(r.Name, r.ID, r.Rule, r.Reason)
	}
	if len(per) > 0 {
		res.Targets = per
	}
	return res
}
