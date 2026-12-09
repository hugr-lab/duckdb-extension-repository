package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Spec 0033 phase A2: a channel's hold (PUT {"hold": "24h"}; spec 0053 phase 4d: the one hold, a
// source has none).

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

// takeBackSinceParam reads a key removal's take_back_since (an RFC 3339 time, once; absent: zero).
// purge_held is gone (spec 0053 phase 5b-1): its request is refused, naming take_back_since.
func takeBackSinceParam(w http.ResponseWriter, r *http.Request) (time.Time, bool) {
	q := r.URL.Query()
	for k, vs := range q {
		switch {
		case k == "purge_held":
			problem(w, http.StatusBadRequest, typeInvalid, "purge_held is gone: take_back_since=<RFC 3339 time> takes back what the key "+
				"published since then")
			return time.Time{}, false
		case k != "take_back_since" || len(vs) != 1:
			problem(w, http.StatusBadRequest, typeInvalid, "the parameter is take_back_since, once")
			return time.Time{}, false
		}
	}
	v, ok := q["take_back_since"]
	if !ok {
		return time.Time{}, true
	}
	t, err := time.Parse(time.RFC3339, v[0])
	if err != nil || t.IsZero() {
		problem(w, http.StatusBadRequest, typeInvalid, "take_back_since is an RFC 3339 time, such as 2026-12-01T00:00:00Z")
		return time.Time{}, false
	}
	return t, true
}
