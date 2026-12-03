package api

import (
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// A tenant's credentials (spec 0049): an OAuth 2.0 client_credentials login with private_key_jwt,
// written by the tenant's administrators and read by them and its auditors. Nothing in one is a
// secret: it names the tenant's client key that signs its assertion. An upstream names one as
// tenant:<name>.

type credentialJSON struct {
	Name     string `json:"name"`
	TokenURL string `json:"token_url"`
	ClientID string `json:"client_id"`
	Scope    string `json:"scope,omitempty"`
	Audience string `json:"audience,omitempty"`
	Prefix   string `json:"prefix"`
	// KeyID is the tenant's client key that signs the assertion; Fingerprint and PublicKey are that
	// key's (the public key a PKIX PEM block, what the source registers for the client).
	KeyID       string `json:"key_id"`
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"public_key"`
	// UsedBy are the upstreams that name the credential (as tenant:<name>).
	UsedBy    []string `json:"used_by"`
	CreatedAt string   `json:"created_at"`
	CreatedBy string   `json:"created_by"`
	ChangedAt string   `json:"changed_at"`
	ChangedBy string   `json:"changed_by"`
	ETag      string   `json:"etag"`
}

func credentialOf(v credential.View, c caller) credentialJSON {
	return credentialJSON{Name: v.Name, TokenURL: v.TokenURL, ClientID: v.ClientID, Scope: v.Scope, Audience: v.Audience, Prefix: v.Prefix,
		KeyID: v.KeyID, Fingerprint: v.Fingerprint,
		PublicKey: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: v.PublicKey})), UsedBy: nonNil(v.UsedBy),
		CreatedAt: timeOf(v.CreatedAt), CreatedBy: createdBy(v.CreatedBy, c), ChangedAt: timeOf(v.ChangedAt),
		ChangedBy: createdBy(v.ChangedBy, c), ETag: versionTag(v.Version)}
}

// credentialErr answers the credential service's refusals before the common mapping.
func (h *Handler) credentialErr(w http.ResponseWriter, err error) {
	if errors.Is(err, credential.ErrInUse) {
		problem(w, http.StatusConflict, typeConflict, strings.TrimPrefix(publicRefusal(err), "credential: in use: "))
		return
	}
	h.serviceErr(w, err, false)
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
	Name     string `json:"name"`
	TokenURL string `json:"token_url"`
	ClientID string `json:"client_id"`
	Scope    string `json:"scope"`
	Audience string `json:"audience"`
	Prefix   string `json:"prefix"`
	KeyID    string `json:"key_id"`
}

func (b credentialBody) spec() credential.Spec {
	return credential.Spec{Name: b.Name, TokenURL: b.TokenURL, ClientID: b.ClientID, Scope: b.Scope, Audience: b.Audience, Prefix: b.Prefix,
		KeyID: b.KeyID}
}

// listCredentialsOf answers a tenant's credentials, by name.
func (h *Handler) listCredentialsOf(w http.ResponseWriter, r *http.Request, c caller, p params) {
	limit, after, ok := page(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	vs, err := h.o.Credentials.List(r.Context(), a, p["t"])
	if err != nil {
		h.credentialErr(w, err)
		return
	}
	vs, next := paged(vs, func(v credential.View) string { return v.Name }, limit, after)
	out := []credentialJSON{}
	for _, v := range vs {
		out = append(out, credentialOf(v, c))
	}
	reply(w, r, http.StatusOK, list("credentials", out, next), "", noStore)
}

// addCredential creates a credential: 201 with it and its ETag.
func (h *Handler) addCredential(w http.ResponseWriter, r *http.Request, c caller, p params) {
	var in credentialBody
	if !body(w, r, &in, maxBody) {
		return
	}
	a, _ := c.actor()
	v, err := h.o.Credentials.Add(r.Context(), a, p["t"], in.spec())
	if err != nil {
		h.credentialErr(w, err)
		return
	}
	w.Header().Set("Location", "/api/v1/tenants/"+p["t"]+"/credentials/"+v.Name)
	reply(w, r, http.StatusCreated, credentialOf(v, c), versionTag(v.Version), noStore)
}

// getCredential answers one credential.
func (h *Handler) getCredential(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	v, err := h.o.Credentials.Get(r.Context(), a, p["t"], p["name"])
	if err != nil {
		h.credentialErr(w, err)
		return
	}
	reply(w, r, http.StatusOK, credentialOf(v, c), versionTag(v.Version), noStore)
}

// putCredential replaces a credential's members (If-Match). The body states every member; its name,
// when it gives one, is the path's.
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
	v, err := h.o.Credentials.Put(r.Context(), a, p["t"], in.spec(), expected)
	if err != nil {
		h.credentialErr(w, err)
		return
	}
	reply(w, r, http.StatusOK, credentialOf(v, c), versionTag(v.Version), noStore)
}

// removeCredential deletes a credential (If-Match); 409, naming them, while an upstream names it.
func (h *Handler) removeCredential(w http.ResponseWriter, r *http.Request, c caller, p params) {
	expected, ok := expectedVersion(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	if err := h.o.Credentials.Remove(r.Context(), a, p["t"], p["name"], expected); err != nil {
		h.credentialErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkCredential makes one token request for a credential now and answers its outcome ("check
// now"): 200 whatever the outcome, which is the answer.
func (h *Handler) checkCredential(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	res, err := h.o.Credentials.Check(r.Context(), a, p["t"], p["name"])
	if err != nil {
		h.credentialErr(w, err)
		return
	}
	reply(w, r, http.StatusOK, res, "", noStore)
}

// listTenantCredentials answers GET /api/v1/tenant-credentials[?tenant=&cursor=&limit=]: the tenants'
// own credentials, for the server's operator (server administrators), by tenant and name, in pages.
// With a tenant's credential its administrator decides which source the tenant talks to; this is
// the operator's view of it: where each posts and sends, and whether an upstream, usage forwarding
// or the licence relay uses it. A credential no upstream names is listed too (a check still makes
// its token requests). Never a credential's other members; a tenant in deletion is left out.
func (h *Handler) listTenantCredentials(w http.ResponseWriter, r *http.Request, c caller, p params) {
	limit, after, ok := page(w, r)
	if !ok {
		return
	}
	tenant := r.URL.Query().Get("tenant")
	if tenant != "" && store.ValidName(tenant) != nil {
		problem(w, http.StatusBadRequest, typeInvalid, "tenant is a tenant's name")
		return
	}
	var from [2]string
	if after != "" {
		t, n, found := strings.Cut(after, "|")
		if !found || t == "" || n == "" {
			problem(w, http.StatusBadRequest, typeInvalid, "the cursor is not one of this list")
			return
		}
		from = [2]string{t, n}
	}
	rows, err := h.o.Store.OperatorCredentials(r.Context(), tenant, from, limit+1)
	if err != nil {
		h.fail(w, err)
		return
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = base64.RawURLEncoding.EncodeToString([]byte(rows[limit-1].Tenant + "|" + rows[limit-1].Name))
	}
	relay := h.o.Licenses != nil && h.o.Licenses.Enabled
	out := []map[string]any{}
	for _, row := range rows {
		host := ""
		if tu, err := url.Parse(row.TokenURL); err == nil {
			host = tu.Host
		}
		ups := []map[string]any{}
		usage, relays := false, false
		for _, u := range row.Upstreams {
			ups = append(ups, map[string]any{"name": u.Name, "forwards_usage": u.ForwardsUsage, "relays_licenses": u.Relays && relay})
			usage, relays = usage || u.ForwardsUsage, relays || u.Relays && relay
		}
		out = append(out, map[string]any{"tenant": row.Tenant, "name": row.Name, "credential": store.TenantCredentialRef(row.Name),
			"prefix": row.Prefix, "token_host": host, "used": len(ups) > 0, "forwards_usage": usage, "relays_licenses": relays,
			"upstreams": ups})
	}
	reply(w, r, http.StatusOK, list("tenant_credentials", out, next), "", noStore)
}
