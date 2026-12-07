package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/authz"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0010: reading events (the audit verb on the tenant, or a server administrator).

type eventJSON struct {
	ID        string          `json:"id"`
	At        string          `json:"at"`
	Kind      string          `json:"kind"`
	V         int             `json:"v"`
	Outcome   string          `json:"outcome"`
	Actor     string          `json:"actor"`
	ActorName string          `json:"actor_name,omitempty"`
	Subject   string          `json:"subject"`
	Data      json.RawMessage `json:"data"`
	Client    string          `json:"client,omitempty"`
	Request   string          `json:"request"`
}

// eventOf is an event for its reader: to a tenant's readers its actor is masked (audit.MaskActor, as
// createdBy masks it), and a masked one shows without name or address.
func eventOf(e store.Event, c caller) eventJSON {
	data := json.RawMessage(e.Data)
	if !json.Valid(data) {
		data = json.RawMessage("{}")
	}
	o := eventJSON{ID: e.ID, At: e.At.UTC().Format(time.RFC3339Nano), Kind: e.Kind, V: e.V, Outcome: e.Outcome, Actor: e.Actor,
		ActorName: e.ActorName, Subject: e.Subject, Data: data, Client: e.Client, Request: e.Request}
	if !c.admin {
		if shown, masked := audit.MaskActor(e.Actor); masked {
			o.Actor, o.ActorName, o.Client = shown, "", ""
		}
	}
	return o
}

// maskedActorFilter keeps an actor filter from undoing the masking (spec 0010): to a reader who is
// not a server administrator, actor=server names every actor masked as server, and any other form
// that is masked is refused (400) with false.
func maskedActorFilter(w http.ResponseWriter, f *store.EventFilter, c caller) bool {
	if c.admin || f.Actor == "" {
		return true
	}
	if _, masked := audit.MaskActor(f.Actor); !masked {
		return true
	}
	if f.Actor != audit.MaskedActor {
		problem(w, http.StatusBadRequest, typeInvalid, "actor: such an actor shows to this reader as "+audit.MaskedActor+": name actor="+audit.MaskedActor)
		return false
	}
	f.Actor, f.MaskedActor = "", true
	return true
}

// eventFilter reads the listing's query: since, until (RFC 3339), kind (spec 0040: a list), actor,
// subject (a prefix), outcome, order (desc, asc), cursor, limit.
func eventFilter(w http.ResponseWriter, r *http.Request) (store.EventFilter, bool) {
	limit, after, ok := page(w, r)
	if !ok {
		return store.EventFilter{}, false
	}
	q := r.URL.Query()
	f := store.EventFilter{Actor: q.Get("actor"), Subject: q.Get("subject"), Outcome: q.Get("outcome"), Limit: limit}
	if len(q["kind"]) > 1 {
		problem(w, http.StatusBadRequest, typeInvalid, "kind is one parameter, a comma-separated list")
		return f, false
	}
	if v := q.Get("kind"); v != "" {
		kinds, not, msg := kindList(v)
		if msg != "" {
			problem(w, http.StatusBadRequest, typeInvalid, msg)
			return f, false
		}
		f.Kinds, f.NotKinds = kinds, not
	}
	for _, t := range []struct {
		name string
		dst  *time.Time
	}{{"since", &f.Since}, {"until", &f.Until}} {
		if v := q.Get(t.name); v != "" {
			at, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				problem(w, http.StatusBadRequest, typeInvalid, t.name+" is an RFC 3339 time")
				return f, false
			}
			*t.dst = at
		}
	}
	switch q.Get("order") {
	case "", "desc":
	case "asc":
		f.Ascending = true
	default:
		problem(w, http.StatusBadRequest, typeInvalid, "order is asc or desc")
		return f, false
	}
	if after != "" {
		at, id, found := strings.Cut(after, "|")
		t, err := time.Parse(time.RFC3339Nano, at)
		if !found || err != nil {
			problem(w, http.StatusBadRequest, typeInvalid, "the cursor is not one this server returned")
			return f, false
		}
		f.AfterAt, f.AfterID = t, id
	}
	return f, true
}

// kindList reads kind (spec 0040): comma-separated kinds of the catalogue or families of them
// (grant.*), none twice, or each after a ! the kinds left out (!install,!grant.*). It answers the
// catalogue's kinds they name (a family's, expanded: an exact match never depends on the
// database's collation), or why the list is refused.
func kindList(v string) (kinds []string, not bool, msg string) {
	entries, seen, named := strings.Split(v, ","), map[string]bool{}, map[string]bool{}
	not = strings.HasPrefix(entries[0], "!")
	for _, e := range entries {
		e, left := strings.CutPrefix(e, "!")
		switch {
		case left != not:
			return nil, false, "kind is a list of kinds, or a list of kinds left out, each after a !, not both"
		case seen[e]:
			return nil, false, "kind names " + e + " twice"
		}
		seen[e] = true
		if family, ok := strings.CutSuffix(e, "*"); ok && strings.HasSuffix(family, ".") {
			found := false
			for _, k := range audit.Kinds() {
				if k := string(k.Kind); strings.HasPrefix(k, family) {
					if found = true; !named[k] {
						named[k], kinds = true, append(kinds, k)
					}
				}
			}
			if !found {
				return nil, false, "kind: no event kind is of the family " + e + " (see /api/v1/event-kinds)"
			}
			continue
		}
		if !audit.Known(audit.Kind(e)) {
			return nil, false, "kind: " + e + " is not an event kind (see /api/v1/event-kinds)"
		}
		if !named[e] {
			named[e], kinds = true, append(kinds, e)
		}
	}
	return kinds, not, ""
}

// eventCursor is the opaque cursor of a listing: the last event's (at, id), or a time covered with
// no id (spec 0040: the next read starts at it).
func eventCursor(at time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func (h *Handler) listEventsOf(w http.ResponseWriter, r *http.Request, c caller, tenantID string, narrow func(*store.EventFilter) (bool, error)) {
	f, ok := eventFilter(w, r)
	if !ok || !maskedActorFilter(w, &f, c) {
		return
	}
	if narrow != nil {
		switch ok, err := narrow(&f); {
		case err != nil:
			h.fail(w, err)
			return
		case !ok:
			refuseRead(w, c)
			return
		}
	}
	// spec 0040: an ascending read stops events.settle behind now (an event can commit after a later
	// one is readable), and covers the time up to there
	var covered time.Time
	if f.Ascending {
		covered = h.o.Now().Add(-h.o.EventSettle)
		if !f.Until.IsZero() && f.Until.Before(covered) {
			covered = f.Until
		}
		f.Until = covered
	}
	limit := f.Limit
	f.Limit = limit + 1
	evs, err := h.o.Store.ListEvents(r.Context(), tenantID, f)
	if err != nil {
		h.fail(w, err)
		return
	}
	// with order=asc, covered_at is the time next stands for (spec 0040), which a reader compares
	// with pruned_through without reading the cursor
	next, coveredAt := "", time.Time{}
	switch {
	case len(evs) > limit: // a full page
		evs = evs[:limit]
		l := evs[len(evs)-1]
		next, coveredAt = eventCursor(l.At, l.ID), l.At
	case f.Ascending && f.AfterAt.After(covered): // a cursor past the covered time keeps its place
		next, coveredAt = eventCursor(f.AfterAt, f.AfterID), f.AfterAt
	case f.Ascending: // the tail: whatever the filter matched, the time covered
		next, coveredAt = eventCursor(covered, ""), covered
	}
	pruned, held, err := h.o.Store.PrunedThrough(r.Context(), tenantID)
	if err != nil {
		h.fail(w, err)
		return
	}
	out := []eventJSON{}
	for _, e := range evs {
		out = append(out, readerEvent(e, c, narrow != nil))
	}
	ans := list("events", out, next)
	if f.Ascending {
		ans["covered_at"] = coveredAt.UTC().Format(time.RFC3339Nano)
	}
	if held { // spec 0040: events at or before it are gone; a reader covered only to before it missed some
		ans["pruned_through"] = pruned.UTC().Format(time.RFC3339Nano)
	}
	reply(w, r, http.StatusOK, ans, "", noStore)
}

func (h *Handler) getEventOf(w http.ResponseWriter, r *http.Request, c caller, tenantID, id string, may func(store.Event) (bool, error)) {
	e, err := h.o.Store.GetEvent(r.Context(), tenantID, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w)
		return
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	if may != nil {
		switch ok, err := may(e); {
		case err != nil:
			h.fail(w, err)
			return
		case !ok:
			refuseRead(w, c)
			return
		}
	}
	reply(w, r, http.StatusOK, readerEvent(e, c, may != nil), "", noStore)
}

// refuseRead answers a read the caller may not make 404, recorded as a refusal (as the access
// rules' refusals).
func refuseRead(w http.ResponseWriter, c caller) {
	note(w, func(sw *statusWriter) { sw.refused, sw.actor = true, c })
	notFound(w)
}

// channelHidden are the kinds a channel's administrators never read (spec 0041): the serving
// plane's (audit.ServingKinds), whose actor is the installing principal, whom a channel's
// administrators do not see.
var channelHidden = func() []string {
	out := make([]string, len(audit.ServingKinds))
	for i, k := range audit.ServingKinds {
		out[i] = string(k)
	}
	return out
}()

// readerEvent is an event for its reader; a channel's administrator reading it (spec 0041) sees an
// actor's id only, never its display name or client address.
func readerEvent(e store.Event, c caller, channelReader bool) eventJSON {
	o := eventOf(e, c)
	if channelReader {
		o.ActorName, o.Client = "", ""
	}
	return o
}

// subjectChannel is the channel a subject is of (channel:<c>, or channel:<c>/…); "" for none.
func subjectChannel(subject string) string {
	rest, ok := strings.CutPrefix(subject, "channel:")
	if !ok {
		return ""
	}
	ch, _, _ := strings.Cut(rest, "/")
	return ch
}

// channelReader reports whether the caller reads the tenant's events as a channel's administrator
// (spec 0041): it may not audit the tenant, so it reads its channels' events only.
func (h *Handler) channelReader(r *http.Request, c caller, tenant string) (bool, error) {
	a, ok := c.actor()
	if !ok {
		return true, nil
	}
	err := h.o.Authz.Allow(r.Context(), a, authz.VerbAudit, authz.Resource{Tenant: tenant})
	if errors.Is(err, authz.ErrDenied) {
		return true, nil
	}
	return false, err
}

// adminsChannel reports whether the caller holds admin on a channel of the tenant.
func (h *Handler) adminsChannel(r *http.Request, c caller, tenant, channel string) (bool, error) {
	a, ok := c.actor()
	if !ok || channel == "" {
		return false, nil
	}
	err := h.o.Authz.Allow(r.Context(), a, authz.VerbAdmin, authz.Resource{Tenant: tenant, Channel: channel})
	if errors.Is(err, authz.ErrDenied) {
		return false, nil
	}
	return err == nil, err
}

func (h *Handler) tenantEvents(w http.ResponseWriter, r *http.Request, c caller, p params) {
	reader, err := h.channelReader(r, c, p["t"])
	if err != nil {
		h.fail(w, err)
		return
	}
	if !reader {
		h.listEventsOf(w, r, c, c.tenant.ID, nil)
		return
	}
	// spec 0041: a channel's administrator names its channel's subject (channel:<c>: that subject
	// and those under channel:<c>/; or a longer prefix), and never reads the installers' kinds
	h.listEventsOf(w, r, c, c.tenant.ID, func(f *store.EventFilter) (bool, error) {
		ch := subjectChannel(f.Subject)
		if ok, err := h.adminsChannel(r, c, p["t"], ch); err != nil || !ok {
			return false, err
		}
		f.SubjectTree = f.Subject == "channel:"+ch
		switch {
		case len(f.Kinds) > 0 && !f.NotKinds:
			f.Kinds = slices.DeleteFunc(f.Kinds, func(k string) bool { return slices.Contains(channelHidden, k) })
			if len(f.Kinds) == 0 {
				return false, nil
			}
		default:
			for _, k := range channelHidden {
				if !slices.Contains(f.Kinds, k) {
					f.Kinds = append(f.Kinds, k)
				}
			}
			f.NotKinds = true
		}
		return true, nil
	})
}

func (h *Handler) tenantEvent(w http.ResponseWriter, r *http.Request, c caller, p params) {
	reader, err := h.channelReader(r, c, p["t"])
	if err != nil {
		h.fail(w, err)
		return
	}
	if !reader {
		h.getEventOf(w, r, c, c.tenant.ID, p["id"], nil)
		return
	}
	// spec 0041: an event a channel's administrator could list only
	h.getEventOf(w, r, c, c.tenant.ID, p["id"], func(e store.Event) (bool, error) {
		if slices.Contains(channelHidden, e.Kind) {
			return false, nil
		}
		return h.adminsChannel(r, c, p["t"], subjectChannel(e.Subject))
	})
}

func (h *Handler) serverEvents(w http.ResponseWriter, r *http.Request, c caller, p params) {
	h.listEventsOf(w, r, c, audit.ServerTenant, nil)
}

func (h *Handler) serverEvent(w http.ResponseWriter, r *http.Request, c caller, p params) {
	h.getEventOf(w, r, c, audit.ServerTenant, p["id"], nil)
}

// eventKinds is the catalogue: each kind with its data fields.
func (h *Handler) eventKinds(w http.ResponseWriter, r *http.Request, c caller, p params) {
	reply(w, r, http.StatusOK, map[string]any{"version": audit.Version, "kinds": audit.Kinds()}, "", "public, max-age=3600")
}
