package api

import (
	"encoding/pem"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
)

// The server's credentials (spec 0049, simplified by spec 0053 phase 5b-4): the configuration file's
// entries and the credential rows a server administrator writes with no restart, one name space. A
// row is an OAuth 2.0 client_credentials login with private_key_jwt; nothing in it is a secret, its
// assertion signed by the server's client key (upstreams.client_key). An upstream names either by
// its bare name. Every route is a server administrator's.

// Where a credential is defined: the configuration file, or a row.
const (
	originFile = "file"
	originRow  = "row"
)

type credentialUseJSON struct {
	Tenant   string `json:"tenant"` // until spec 0053's phase 5b-6 an upstream is a tenant's
	Upstream string `json:"upstream"`
}

type credentialJSON struct {
	Name        string `json:"name"`
	Origin      string `json:"origin"` // row
	Kind        string `json:"kind"`   // client_credentials
	TokenURL    string `json:"token_url"`
	ClientID    string `json:"client_id"`
	Scope       string `json:"scope,omitempty"`
	Audience    string `json:"audience,omitempty"`
	Prefix      string `json:"prefix"`
	AllowPublic bool   `json:"allow_public"`
	// UsedBy are the upstreams that name the credential.
	UsedBy    []credentialUseJSON `json:"used_by"`
	CreatedAt string              `json:"created_at"`
	CreatedBy string              `json:"created_by"`
	ChangedAt string              `json:"changed_at"`
	ChangedBy string              `json:"changed_by"`
	ETag      string              `json:"etag"`
}

func credentialOf(v credential.View, c caller) credentialJSON {
	uses := []credentialUseJSON{}
	for _, u := range v.UsedBy {
		uses = append(uses, credentialUseJSON{Tenant: u.Tenant, Upstream: u.Upstream})
	}
	return credentialJSON{Name: v.Name, Origin: originRow, Kind: "client_credentials", TokenURL: v.TokenURL, ClientID: v.ClientID,
		Scope: v.Scope, Audience: v.Audience, Prefix: v.Prefix, AllowPublic: v.AllowPublic, UsedBy: uses,
		CreatedAt: timeOf(v.CreatedAt), CreatedBy: createdBy(v.CreatedBy, c), ChangedAt: timeOf(v.ChangedAt),
		ChangedBy: createdBy(v.ChangedBy, c), ETag: versionTag(v.Version)}
}

// fileEntryOf is a file entry as the API shows it: its name, kind, tenants, prefixes and whether it
// allows public releases, never its settings.
func fileEntryOf(i credential.Info) map[string]any {
	return map[string]any{"name": i.Name, "origin": originFile, "kind": i.Kind, "tenants": nonNil(i.Tenants),
		"prefixes": nonNil(i.Prefixes), "allow_public": i.AllowPublic}
}

// fileEntry is the file's entry of a name, when there is one.
func (h *Handler) fileEntry(name string) (credential.Info, bool) {
	if h.o.Upstreams == nil {
		return credential.Info{}, false
	}
	for _, i := range h.o.Upstreams.Credentials.Infos() {
		if i.Name == name {
			return i, true
		}
	}
	return credential.Info{}, false
}

// credentialErr answers the credential service's refusals before the common mapping.
func (h *Handler) credentialErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, credential.ErrInUse):
		problem(w, http.StatusConflict, typeConflict, strings.TrimPrefix(publicRefusal(err), "credential: in use: "))
	case errors.Is(err, credential.ErrFileEntry):
		problem(w, http.StatusConflict, typeConflict, strings.TrimPrefix(publicRefusal(err), "credential: a file entry: "))
	default:
		h.serviceErr(w, err, false)
	}
}

// credentialRoute answers 404 on a server without the credential service.
func credentialRoute(f handler) handler {
	return func(h *Handler, w http.ResponseWriter, r *http.Request, c caller, p params) {
		if h.o.Credentials == nil {
			notFound(w)
			return
		}
		f(h, w, r, c, p)
	}
}

type credentialBody struct {
	Name        string `json:"name"`
	TokenURL    string `json:"token_url"`
	ClientID    string `json:"client_id"`
	Scope       string `json:"scope"`
	Audience    string `json:"audience"`
	Prefix      string `json:"prefix"`
	AllowPublic bool   `json:"allow_public"`
}

func (b credentialBody) spec() credential.Spec {
	return credential.Spec{Name: b.Name, TokenURL: b.TokenURL, ClientID: b.ClientID, Scope: b.Scope, Audience: b.Audience, Prefix: b.Prefix,
		AllowPublic: b.AllowPublic}
}

// listCredentials answers GET /api/v1/credentials: the file's entries (names, kinds, tenants and
// prefixes, never their settings) and the rows, by name. Bounded by the file and by
// limits.ceilings.credentials, so not paged.
func (h *Handler) listCredentials(w http.ResponseWriter, r *http.Request, c caller, p params) {
	type entry struct {
		name string
		v    any
	}
	var all []entry
	if h.o.Upstreams != nil {
		for _, i := range h.o.Upstreams.Credentials.Infos() {
			all = append(all, entry{i.Name, fileEntryOf(i)})
		}
	}
	if h.o.Credentials != nil {
		a, _ := c.actor()
		vs, err := h.o.Credentials.List(r.Context(), a)
		if err != nil {
			h.credentialErr(w, err)
			return
		}
		for _, v := range vs {
			all = append(all, entry{v.Name, credentialOf(v, c)})
		}
	}
	slices.SortStableFunc(all, func(x, y entry) int { return strings.Compare(x.name, y.name) })
	out := make([]any, 0, len(all))
	for _, e := range all {
		out = append(out, e.v)
	}
	reply(w, r, http.StatusOK, map[string]any{"credentials": out}, "", noStore)
}

// addCredential creates a row: 201 with it and its ETag.
func (h *Handler) addCredential(w http.ResponseWriter, r *http.Request, c caller, p params) {
	var in credentialBody
	if !body(w, r, &in, maxBody) {
		return
	}
	a, _ := c.actor()
	v, err := h.o.Credentials.Add(r.Context(), a, in.spec())
	if err != nil {
		h.credentialErr(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/credentials/"+v.Name)
	reply(w, r, http.StatusCreated, credentialOf(v, c), versionTag(v.Version), noStore)
}

// getCredential answers one credential: a row, with its ETag, or the file's entry of the name.
func (h *Handler) getCredential(w http.ResponseWriter, r *http.Request, c caller, p params) {
	if i, ok := h.fileEntry(p["name"]); ok {
		reply(w, r, http.StatusOK, fileEntryOf(i), "", noStore)
		return
	}
	if h.o.Credentials == nil {
		notFound(w)
		return
	}
	a, _ := c.actor()
	v, err := h.o.Credentials.Get(r.Context(), a, p["name"])
	if err != nil {
		h.credentialErr(w, err)
		return
	}
	reply(w, r, http.StatusOK, credentialOf(v, c), versionTag(v.Version), noStore)
}

// putCredential replaces a row's members (If-Match). The body states every member; its name, when it
// gives one, is the path's.
func (h *Handler) putCredential(w http.ResponseWriter, r *http.Request, c caller, p params) {
	expected, ok := expectedVersion(w, r)
	if !ok {
		return
	}
	var in credentialBody
	if !body(w, r, &in, maxBody) {
		return
	}
	if in.Name != "" && in.Name != p["name"] {
		problem(w, http.StatusBadRequest, typeInvalid, "a credential's name does not change")
		return
	}
	in.Name = p["name"]
	a, _ := c.actor()
	v, err := h.o.Credentials.Put(r.Context(), a, in.spec(), expected)
	if err != nil {
		h.credentialErr(w, err)
		return
	}
	reply(w, r, http.StatusOK, credentialOf(v, c), versionTag(v.Version), noStore)
}

// removeCredential deletes a row (If-Match); 409, naming them, while an upstream names it.
func (h *Handler) removeCredential(w http.ResponseWriter, r *http.Request, c caller, p params) {
	expected, ok := expectedVersion(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	if err := h.o.Credentials.Remove(r.Context(), a, p["name"], expected); err != nil {
		h.credentialErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkCredential makes one token request for a row now and answers its outcome ("check now"): 200
// whatever the outcome, which is the answer.
func (h *Handler) checkCredential(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	res, err := h.o.Credentials.Check(r.Context(), a, p["name"])
	if err != nil {
		h.credentialErr(w, err)
		return
	}
	reply(w, r, http.StatusOK, res, "", noStore)
}

// clientKey answers GET /api/v1/credentials/client-key: the server's client key's public key (a PKIX
// PEM block with nothing before or after it, what a token endpoint registers for the client) and
// fingerprint; 404 without one (upstreams.client_key). Never its reference. A key not opened yet (its
// key source failed at start) is opened now: a key source that fails again is 503, to be tried
// again; a key refused (another key's fingerprint) is the server's log's.
func (h *Handler) clientKey(w http.ResponseWriter, r *http.Request, c caller, p params) {
	if h.o.Keys == nil || !h.o.Keys.ClientKeyConfigured() {
		writeProblem(w, http.StatusNotFound, typeNotFound, "no client key: upstreams.client_key names the key that signs the credential rows' "+
			"assertions", true)
		return
	}
	k, err := h.o.Keys.OpenClientKey(r.Context())
	if err != nil {
		h.o.Log.Warn("api: the server's client key could not be opened", "error", err)
		w.Header().Set("Retry-After", "5")
		problem(w, http.StatusServiceUnavailable, typeUnavailable, "the client key could not be opened now: see the server's log")
		return
	}
	out := map[string]any{"public_key": string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: k.PublicKey})),
		"fingerprint": k.Fingerprint}
	if pr := keys.Protection(h.o.Keys.Signers, k.Ref); pr != "" {
		out["protection"] = pr // spec 0026
	}
	reply(w, r, http.StatusOK, out, "", noStore)
}
