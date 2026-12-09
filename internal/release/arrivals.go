package release

import (
	"context"
	"errors"
	"slices"

	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// PlaceArrivals places one of the tenant's sources' builds of names that just arrived in the
// catalogue (spec 0053 phase 4b: an upstream's run, a lazy or pull-through fetch, a bundle import
// fill the catalogue, and a build reaches a channel only by its rules) into the channels that take
// them, at once, as the placement pass's look would, its reads narrowed to those names: each
// channel whose rule of a name names the source places by that rule, and each channel that follows
// the source takes a name with no rule by the follow (spec 0053's precedence). only, when set, is
// the one channel placed (a fetch's asking channel: the others are the pass's). The pass keeps its
// bookkeeping (a look's record, a waiting version's tell, a loss's event) for its next look. No
// lease is taken: a placement is made under its channel's lock, and the same build placed twice is
// one release. A failure on one name or channel does not stop the others; the first is returned; a
// cancelled context stops them (the pass catches up).
func (s *Service) PlaceArrivals(ctx context.Context, tenantID, source string, names []string, only string) error {
	if len(names) == 0 {
		return nil
	}
	names = slices.Compact(slices.Sorted(slices.Values(names)))
	var channels []string
	if err := s.Store.InTx(ctx, "", func(tx *store.Tx) error {
		var err error
		channels, err = tx.SourceChannels(ctx, tenantID, source, names)
		return err
	}); err != nil {
		return err
	}
	var first error
	for _, id := range channels {
		if only != "" && id != only {
			continue
		}
		if err := s.placeArrivals(ctx, tenantID, id, source, names); err != nil && first == nil {
			first = err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return first
}

// PlaceBuild places a build that a publication or an administrator's add just landed in the
// catalogue (spec 0053 phase 4c: the developer kit publishes into the catalogue, and the channels
// whose rules or follows take its source place it at once, as an upstream's arrivals are; phase 5a-3:
// the tenant's own source follows and takes automatic rules as any source), then answers every
// channel the build is released in. An error says a placement failed (the placement pass finishes
// it) or the placements could not be read; then no placements are answered. tenantID is the tenant
// the build arrived in (spec 0053 phase 5a-4: the publishing tenant; a build names none).
func (s *Service) PlaceBuild(ctx context.Context, tenantID string, b store.Build) ([]store.Placed, error) {
	if err := s.PlaceArrivals(ctx, tenantID, b.Source, []string{b.Name}, ""); err != nil {
		return nil, err
	}
	return s.Store.PlacementsOf(ctx, tenantID, b.ID)
}

// placeArrivals is PlaceArrivals in one channel.
func (s *Service) placeArrivals(ctx context.Context, tenantID, channelID, source string, names []string) error {
	ch, err := s.channelByID(ctx, channelID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil || !pkgtype.Known(ch.PackageType) {
		return err
	}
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
