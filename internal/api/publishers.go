package api

import (
	"net/http"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/tenants"
)

// Spec 0023, spec 0053 phase 5a-3: a tenant's publisher keys (its administrators write them, its
// auditors read them): a request one of them signs publishes as the tenant.

type publisherKeyJSON struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Title       string `json:"title"`
	PublicKey   string `json:"public_key"`
	ExpiresAt   string `json:"expires_at,omitempty"`
	CreatedAt   string `json:"created_at"`
	CreatedBy   string `json:"created_by"`
	LastUsedAt  string `json:"last_used_at,omitempty"`
}

func publisherKeyOf(k store.PublisherKey, c caller) publisherKeyJSON {
	return publisherKeyJSON{ID: k.ID, Type: k.Type, Fingerprint: k.Fingerprint, Title: k.Title, PublicKey: k.PublicKey,
		ExpiresAt: timeOf(k.ExpiresAt), CreatedAt: timeOf(k.CreatedAt), CreatedBy: createdBy(k.CreatedBy, c), LastUsedAt: timeOf(k.LastUsedAt)}
}

// publisherWhoami is what a publisher key's signed request is (spec 0053 phase 5a-3): the tenant, the
// source it publishes into (tenant:<the tenant's name>), and the key. A key holds no grant.
func publisherWhoami(c caller) map[string]any {
	return map[string]any{"tenant": c.tenant.Name, "source": store.SourceTenantPrefix + c.tenant.Name,
		"key": map[string]string{"id": c.pub.KeyID, "fingerprint": c.pub.Fingerprint}}
}

// listPublisherKeys lists the tenant's keys, oldest first.
func (h *Handler) listPublisherKeys(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	ks, err := h.o.Auth.ReadPublisherKeys(r.Context(), a, p["t"])
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	out := []publisherKeyJSON{}
	for _, k := range ks {
		out = append(out, publisherKeyOf(k, c))
	}
	reply(w, r, http.StatusOK, map[string]any{"keys": out}, "", noStore)
}

// getPublisherKey reads one of the tenant's keys.
func (h *Handler) getPublisherKey(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	ks, err := h.o.Auth.ReadPublisherKeys(r.Context(), a, p["t"])
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	for _, k := range ks {
		if k.ID == p["id"] {
			reply(w, r, http.StatusOK, publisherKeyOf(k, c), "", noStore)
			return
		}
	}
	notFound(w)
}

// addPublisherKey registers a public SSH key on the tenant (spec 0023).
func (h *Handler) addPublisherKey(w http.ResponseWriter, r *http.Request, c caller, p params) {
	var in struct {
		PublicKey string `json:"public_key"` // an OpenSSH line
		ExpiresAt string `json:"expires_at"` // RFC 3339, within the publisher_key_lifetime ceiling; "": never
	}
	if !body(w, r, &in, maxBody) {
		return
	}
	var exp time.Time
	if in.ExpiresAt != "" {
		var err error
		if exp, err = time.Parse(time.RFC3339, in.ExpiresAt); err != nil {
			problem(w, http.StatusBadRequest, typeInvalid, "expires_at is an RFC 3339 time (within limits.ceilings.publisher_key_lifetime), or absent")
			return
		}
	}
	a, _ := c.actor()
	k, err := h.o.Auth.AddPublisherKey(r.Context(), a, p["t"], in.PublicKey, exp)
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	created(w, r, "/api/v1/tenants/"+esc(p["t"])+"/publisher-keys/"+esc(k.ID), publisherKeyOf(k, c), "-")
}

// removePublisherKey removes one of the tenant's keys; it stops working at once (204).
// ?purge_held=true purges the entries published with it that no release holds (spec 0053), and
// answers what it purged and the entries it kept, revoked: released, with how many of the tenant's
// channels hold them, still served there until their bodies are blocked; a tenant administrator's.
func (h *Handler) removePublisherKey(w http.ResponseWriter, r *http.Request, c caller, p params) {
	purge, ok := purgeHeldParam(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	hp, err := h.o.Auth.RemovePublisherKey(r.Context(), a, p["t"], p["id"], purge)
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	if !purge {
		noContent(w)
		return
	}
	reply(w, r, http.StatusOK, purgeJSON(hp), "", noStore)
}

// purgeEntryJSON is an entry a purge removed or kept.
type purgeEntryJSON struct {
	Build    string `json:"build"`
	Name     string `json:"name"`
	Version  string `json:"version"`
	Platform string `json:"platform"`
	Slot     string `json:"slot"`
	Channels *int   `json:"channels,omitempty"` // a kept entry's: the tenant's channels holding a release of it
}

// purgeJSON is what a key's removal with purge_held purged and kept.
func purgeJSON(hp tenants.HeldPurge) any {
	out := struct {
		Purged []purgeEntryJSON `json:"purged"`
		Kept   []purgeEntryJSON `json:"kept"`
	}{Purged: []purgeEntryJSON{}, Kept: []purgeEntryJSON{}}
	for _, b := range hp.Purged {
		out.Purged = append(out.Purged, purgeEntryJSON{Build: b.ID, Name: b.Name, Version: b.PackageVersion, Platform: b.Platform, Slot: b.Slot()})
	}
	for _, k := range hp.Kept {
		n := k.Channels
		out.Kept = append(out.Kept, purgeEntryJSON{Build: k.ID, Name: k.Name, Version: k.PackageVersion, Platform: k.Platform, Slot: k.Slot(), Channels: &n})
	}
	return out
}
