package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033 phase A2: a channel's hold (PUT {"hold": "24h"}; spec 0053 phase 4d: a publisher's and an
// upstream's go).

// readHold reads a hold's body, {"hold": "<duration>"} ("0s" or "0" for none), or answers 400.
func readHold(w http.ResponseWriter, r *http.Request) (time.Duration, bool) {
	var in struct {
		Hold *string `json:"hold"`
	}
	if !body(w, r, &in, maxBody) {
		return 0, false
	}
	if in.Hold == nil {
		problem(w, http.StatusBadRequest, typeInvalid, `hold is required: a duration such as "24h", "0s" for none`)
		return 0, false
	}
	d, err := time.ParseDuration(strings.TrimSpace(*in.Hold))
	if err != nil {
		problem(w, http.StatusBadRequest, typeInvalid, `hold is a duration such as "24h", "0s" for none`)
		return 0, false
	}
	if err := store.ValidHold(d); err != nil {
		problem(w, http.StatusBadRequest, typeInvalid, publicMessage(err))
		return 0, false
	}
	return d, true
}

// channelHold reads a channel's hold: GET …/channels/{c}/hold.
func (h *Handler) channelHold(w http.ResponseWriter, r *http.Request, c caller, p params) {
	a, _ := c.actor()
	d, err := h.o.Releases.ChannelHold(r.Context(), a, p["t"], p["c"])
	if err != nil {
		h.serviceErr(w, err, false)
		return
	}
	reply(w, r, http.StatusOK, map[string]any{"channel": p["c"], "hold": d.String()}, "", noStore)
}

// setChannelHold sets a channel's hold: PUT …/channels/{c}/hold {"hold": "24h"}.
func (h *Handler) setChannelHold(w http.ResponseWriter, r *http.Request, c caller, p params) {
	d, ok := readHold(w, r)
	if !ok {
		return
	}
	a, _ := c.actor()
	if _, err := h.o.Releases.SetChannelHold(r.Context(), a, p["t"], p["c"], d); err != nil {
		h.serviceErr(w, err, false)
		return
	}
	reply(w, r, http.StatusOK, map[string]any{"channel": p["c"], "hold": d.String()}, "", noStore)
}

// purgeHeldParam reads a key removal's purge_held (true or false, once; absent: false).
func purgeHeldParam(w http.ResponseWriter, r *http.Request) (bool, bool) {
	q := r.URL.Query()
	for k, vs := range q {
		if k != "purge_held" || len(vs) != 1 {
			problem(w, http.StatusBadRequest, typeInvalid, "the parameter is purge_held, once")
			return false, false
		}
	}
	switch q.Get("purge_held") {
	case "", "false":
		return false, true
	case "true":
		return true, true
	}
	problem(w, http.StatusBadRequest, typeInvalid, "purge_held is true or false")
	return false, false
}
