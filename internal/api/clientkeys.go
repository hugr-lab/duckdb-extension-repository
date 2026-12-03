package api

import (
	"encoding/pem"
	"errors"
	"net/http"

	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// A tenant's client keys (spec 0049): the keys that sign its credentials' assertions. A server
// administrator registers one by its signer reference, the tenant's administrators and auditors
// read them, its administrators retire one.

type clientKeyJSON struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
	Retired     bool   `json:"retired"`
	// PublicKey is a PKIX PEM block with nothing before or after it: what the source of a private
	// upstream registers for the client.
	PublicKey string `json:"public_key"`
	// Credentials are the names of the tenant's credentials that name the key: it is not retired
	// while there is one.
	Credentials []string `json:"credentials"`
	SignerRef   string   `json:"signer_ref,omitempty"` // server administrators only
	Protection  string   `json:"protection,omitempty"` // server administrators only (spec 0026)
	CreatedAt   string   `json:"created_at"`
	RetiredAt   string   `json:"retired_at,omitempty"`
	ETag        string   `json:"etag"`
}

func (h *Handler) clientKeyOf(k store.ClientKey, c caller, credentials []string) clientKeyJSON {
	o := clientKeyJSON{ID: k.ID, Fingerprint: k.Fingerprint, Retired: k.Retired(),
		PublicKey:   string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: k.PublicKey})),
		Credentials: nonNil(credentials), CreatedAt: timeOf(k.CreatedAt), RetiredAt: timeOf(k.RetiredAt), ETag: versionTag(k.Version)}
	if c.admin {
		o.SignerRef = k.SignerRef
		o.Protection = keys.Protection(h.o.Keys.Signers, k.SignerRef)
	}
	return o
}

// listClientKeys answers a tenant's client keys, oldest first, the retired ones too.
func (h *Handler) listClientKeys(w http.ResponseWriter, r *http.Request, c caller, p params) {
	limit, after, ok := page(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	ks, err := h.o.Keys.ListClient(r.Context(), a, p["t"])
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	key := func(k store.ClientKey) string {
		return k.CreatedAt.UTC().Format("20060102T150405.000000000") + "|" + k.ID
	}
	ks, next := paged(ks, key, limit, after)
	named := map[string][]string{}
	if len(ks) > 0 {
		if named, err = h.o.Store.CredentialsNaming(r.Context(), ks[0].TenantID); err != nil {
			h.fail(w, err)
			return
		}
	}
	out := []clientKeyJSON{}
	for _, k := range ks {
		out = append(out, h.clientKeyOf(k, c, named[k.ID]))
	}
	reply(w, r, http.StatusOK, list("client_keys", out, next), "", noStore)
}

// addClientKey registers a client key by its signer reference (a server administrator's act: it
// points kista at a key).
func (h *Handler) addClientKey(w http.ResponseWriter, r *http.Request, c caller, p params) {
	var in struct {
		SignerRef string `json:"signer_ref"`
	}
	if !body(w, r, &in, maxBody) {
		return
	}
	a, _ := c.actor()
	k, err := h.o.Keys.AddClient(r.Context(), a, p["t"], in.SignerRef)
	if errors.Is(err, keys.ErrSource) {
		// the key source failed, not the reference: try again. Its words stay in the log.
		h.o.Log.Warn("api: a key source failed while a client key was registered", "error", err)
		w.Header().Set("Retry-After", "5")
		problem(w, http.StatusServiceUnavailable, typeUnavailable, "the key source could not be used now: try again")
		return
	}
	if err != nil {
		h.keyAddErr(w, err) // 400 for a reference not allowed or a key the source refuses
		return
	}
	// no Location: a key has no route of its own, the list carries it
	reply(w, r, http.StatusCreated, h.clientKeyOf(k, c, nil), versionTag(k.Version), noStore) // a new key: no credential names it
}

// retireClientKey retires a live client key (If-Match: the key's etag from the list).
func (h *Handler) retireClientKey(w http.ResponseWriter, r *http.Request, c caller, p params) {
	expected, ok := expectedVersion(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	k, err := h.o.Keys.RetireClient(r.Context(), a, p["t"], p["id"], expected)
	if err != nil {
		h.channelErr(w, err, false)
		return
	}
	reply(w, r, http.StatusOK, h.clientKeyOf(k, c, nil), versionTag(k.Version), noStore) // retired: none named it
}
