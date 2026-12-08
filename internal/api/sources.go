package api

import (
	"net/http"

	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0031: a name's source in a channel.

type sourceJSON struct {
	Name      string         `json:"name"`
	Source    string         `json:"source"` // "": none; the next release of the name sets it
	SetBy     string         `json:"set_by,omitempty"`
	SetAt     string         `json:"set_at,omitempty"`
	Available map[string]int `json:"available"` // the sources with releases of the name here, each with its count
	// spec 0033: the rule's mode, the newest version the channel holds and the newest in the
	// catalogue (of the source), the placement pass's last outcome
	Mode      string `json:"mode,omitempty"`
	Current   string `json:"current,omitempty"`
	Newest    string `json:"newest,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
	OutcomeAt string `json:"outcome_at,omitempty"`
	// spec 0041: the newest version the rule could take that the channel has not had, and when its
	// next automatic placement can happen while it waits for a hold; omitted for none
	Waiting    string `json:"waiting,omitempty"`
	WaitsUntil string `json:"waits_until,omitempty"`
	WaitsFor   string `json:"waits_for,omitempty"` // the version waits_until is of
	// spec 0053 phase 4d: the removed source the rule replaced, whose releases the channel serves
	// until the rule's source has a current release of the name (current is its); omitted otherwise
	Serving string `json:"serving,omitempty"`
}

func sourceOf(v release.SourceView, c caller) sourceJSON {
	o := sourceJSON{Name: v.Name, Source: v.Source, Available: v.Available}
	if v.Source != "" {
		o.SetBy, o.SetAt = createdBy(v.SetBy, c), timeOf(v.SetAt)
		o.Mode, o.Current, o.Newest, o.Outcome = v.Mode, v.Current, v.Newest, v.Outcome
		o.Waiting, o.WaitsUntil, o.WaitsFor, o.Serving = v.Waiting, timeOf(v.WaitsUntil), v.WaitsFor, v.Serving
		if v.Outcome != "" {
			o.OutcomeAt = timeOf(v.OutcomeAt)
		}
	}
	return o
}

func (h *Handler) channelSources(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	vs, err := h.o.Releases.Sources(r.Context(), a, p["t"], p["c"])
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	out := []sourceJSON{}
	for _, v := range vs {
		out = append(out, sourceOf(v, c))
	}
	reply(w, r, http.StatusOK, map[string]any{"sources": out}, "", noStore)
}

func (h *Handler) channelSource(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	v, err := h.o.Releases.Source(r.Context(), a, p["t"], p["c"], p["name"])
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	reply(w, r, http.StatusOK, sourceOf(v, c), "", noStore)
}

func (h *Handler) setChannelSource(w http.ResponseWriter, r *http.Request, c caller, p params) {
	var in struct {
		Source string `json:"source"`
		Mode   string `json:"mode"` // spec 0033: auto or manual; absent keeps the rule's (none for a new one)
	}
	if !body(w, r, &in, maxBody) {
		return
	}
	a, _ := c.actor()
	v, err := h.o.Releases.SetSource(r.Context(), a, p["t"], p["c"], p["name"], in.Source, in.Mode)
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	reply(w, r, http.StatusOK, sourceOf(v, c), "", noStore)
}

func (h *Handler) clearChannelSource(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	if err := h.o.Releases.ClearSource(r.Context(), a, p["t"], p["c"], p["name"]); err != nil {
		h.serviceErr(w, err, false)
		return
	}
	noContent(w)
}

// Spec 0033: a channel following a whole source.

type followJSON struct {
	Source string `json:"source"`
	// Mode is the follow's (spec 0053): auto places each new version of the source's names, manual
	// takes the names and leaves their versions to an administrator
	Mode  string `json:"mode"`
	SetBy string `json:"set_by"`
	SetAt string `json:"set_at"`
}

func followOf(v release.FollowView, c caller) followJSON {
	return followJSON{Source: v.Source, Mode: v.Mode, SetBy: createdBy(v.SetBy, c), SetAt: timeOf(v.SetAt)}
}

func (h *Handler) channelFollows(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	vs, err := h.o.Releases.Follows(r.Context(), a, p["t"], p["c"])
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	out := []followJSON{}
	for _, v := range vs {
		out = append(out, followOf(v, c))
	}
	reply(w, r, http.StatusOK, map[string]any{"follows": out}, "", noStore)
}

func (h *Handler) channelFollow(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	v, err := h.o.Releases.Follow(r.Context(), a, p["t"], p["c"], p["source"])
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	reply(w, r, http.StatusOK, followOf(v, c), "", noStore)
}

// setChannelFollow answers PUT …/follows/{source}, with an optional body {"mode": "auto"|"manual"}
// (spec 0053 phase 4c): without one, or without a mode, a new follow is auto and an existing one
// keeps its mode.
func (h *Handler) setChannelFollow(w http.ResponseWriter, r *http.Request, c caller, p params) {
	var in struct {
		Mode string `json:"mode"`
	}
	if (r.ContentLength != 0 || len(r.TransferEncoding) > 0) && !body(w, r, &in, maxBody) {
		return
	}
	if in.Mode != "" && in.Mode != store.RuleAuto && in.Mode != store.RuleManual {
		problem(w, http.StatusBadRequest, typeInvalid, "mode is auto or manual")
		return
	}
	a, _ := c.actor()
	v, err := h.o.Releases.SetFollow(r.Context(), a, p["t"], p["c"], p["source"], in.Mode)
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	reply(w, r, http.StatusOK, followOf(v, c), "", noStore)
}

func (h *Handler) removeChannelFollow(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	if err := h.o.Releases.RemoveFollow(r.Context(), a, p["t"], p["c"], p["source"]); err != nil {
		h.serviceErr(w, err, false)
		return
	}
	noContent(w)
}
