package release

import (
	"context"
	"errors"
	"slices"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// PlaceArrivals places a source's builds of names that just arrived in the catalogue (spec 0053
// phase 4b: an upstream's run, a lazy or pull-through fetch, a bundle import fill the catalogue, and
// a build reaches a channel only by its rules) into the channels that place them at once
// (store.SourceChannels; phase 5b-6, P22: a publication in its tenant's channels; an upstream's
// arrival in the passthrough channels that follow it and, for a lazy fetch, the asking channel, only;
// every other channel by the placement pass), as the pass's look would, its reads narrowed to those
// names: each channel whose rule of a name names the source places by that rule, and each channel
// that follows the source takes a name with no rule by the follow (spec 0053's precedence). The pass
// keeps its bookkeeping (a look's record, a waiting version's tell, a loss's event) for its next
// look. No lease is taken: a placement is made under its channel's lock, and the same build placed
// twice is one release. A failure on one name or channel does not stop the others; the first is
// returned; a cancelled context stops them (the pass catches up).
func (s *Service) PlaceArrivals(ctx context.Context, source string, names []string, only string) error {
	if len(names) == 0 {
		return nil
	}
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	var channels []string
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		channels, err = tx.SourceChannels(ctx, source, names, only)
		return err
	}); err != nil {
		return err
	}
	var first error
	for _, id := range channels {
		if err := s.placeArrivals(ctx, id, source, names); err != nil && first == nil {
			first = err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	// the other channels that take the source, of any tenant, are the pass's: it looks now, not at
	// its next interval (the coordinator's review of 5b-6)
	s.kicked()
	return first
}

// PlaceBuild places a build that a publication or an administrator's add just landed in the
// catalogue (spec 0053 phase 4c: the developer kit publishes into the catalogue, and the channels
// whose rules or follows take its source place it at once; phase 5a-3: the tenant's own source
// follows and takes automatic rules as any source; phase 5b-6, P22: its tenant's channels, another
// tenant's by the placement pass), then answers every channel of tenantID, the publishing tenant,
// the build is released in. An error says a placement failed (the placement pass finishes it) or the
// placements could not be read; then no placements are answered.
func (s *Service) PlaceBuild(ctx context.Context, tenantID string, b store.Build) ([]store.Placed, error) {
	if err := s.PlaceArrivals(ctx, b.Source, []string{b.Name}, ""); err != nil {
		return nil, err
	}
	return s.Store.PlacementsOf(ctx, tenantID, b.ID)
}

// placeArrivals is PlaceArrivals in one channel.
func (s *Service) placeArrivals(ctx context.Context, channelID, source string, names []string) error {
	ch, err := s.channelByID(ctx, channelID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil || !pkgtype.Known(ch.PackageType) {
		return err
	}
	// spec 0053 phase 5b-6 (P25, the coordinator's review): a passthrough channel whose upstream does
	// not fit it takes nothing; the pass places what arrived once it fits
	if unfit, err := s.unfitNow(ctx, ch); err != nil || unfit {
		return err
	}
	tenantID := ch.TenantID
	sel, err := s.Store.ChannelSources(ctx, channelID, names...) // the arriving names' rules only
	if err != nil {
		return err
	}
	var first error
	fail := func(err error) {
		if first == nil {
			first = err
		}
	}
	var lk *followLook // read once, when a name with no rule of the source is the follow's
	following := true
	f := store.DueFollow{TenantID: tenantID, ChannelID: channelID, Source: source, PackageType: ch.PackageType}
	for _, name := range names {
		r, ruled := sel[name]
		if ruled && r.Source == source {
			res, err := s.placeRule(ctx, store.DueRule{TenantID: tenantID, ChannelID: channelID, Name: name, Source: source, Mode: r.Mode,
				PackageType: ch.PackageType}, nil)
			if err != nil {
				fail(err)
			} else if res.failure != "" {
				fail(errors.New(res.failure))
			}
			continue
		}
		if !following {
			continue
		}
		if lk == nil {
			look, ok, err := s.followLook(ctx, f, sel, names...)
			if err != nil {
				return err
			}
			if following = ok; !ok {
				continue // the channel does not follow the source: only its rules of it place
			}
			lk = &look
		}
		res, _, _, err := s.followName(ctx, *lk, f, name, r, ruled, nil)
		if err != nil {
			fail(err)
		} else if res.failure != "" {
			fail(errors.New(res.failure))
		}
	}
	return first
}
