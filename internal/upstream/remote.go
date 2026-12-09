package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/credential"
	"github.com/hugr-lab/duckdb-extension-repository/internal/egress"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// A repository mirror's kista remote (spec 0039): its dash routes, of which this kista reads -/names
// ("*" on a mirror). Spec 0053 phase 5b-1 (the owner's): a remote's revocations are never read or
// applied; a version removed there is no longer synced, what landed here staying.

// errNewerAPI is a dash route (-/names) answering an api above 1 (spec 0046): wire major 1 is frozen
// at "api": 1 and a next major is a new route, so this is not read as 1. The run fails, reads nothing
// and forgets nothing.
var errNewerAPI = errors.New("the source's routes answer an api newer than this kista reads (1): upgrade this kista")

// errNotKista is a remote whose -/names is a missing path, or answers another shape.
var errNotKista = errors.New("the source answers no names: not a kista, suspended or gone")

// SourceAhead is what an upstream's last run met of a source newer than this kista (spec 0046), for
// the administrators' view: its dash routes answered an api this kista does not read.
type SourceAhead struct {
	API bool `json:"api,omitempty"`
}

// AheadOf reads SourceAhead from an upstream's last run; ok is false when there is none.
func AheadOf(lastRun string) (SourceAhead, bool) {
	var r Result
	if lastRun == "" || json.Unmarshal([]byte(lastRun), &r) != nil {
		return SourceAhead{}, false
	}
	if r.Ahead == nil {
		return SourceAhead{}, false
	}
	return *r.Ahead, true
}

// OlderThanSource says, from an upstream's last run, that this kista is older than its source
// (spec 0046), or nothing.
func OlderThanSource(lastRun string) string {
	if a, _ := AheadOf(lastRun); a.API {
		return "This kista is older than its source: its names are not read until an upgrade."
	}
	return ""
}

var cursorRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,512}$`)

// getPage fetches one page of at most limit bytes into w: a 401 forgets the token once (as download does), a 429 or 503
// with a short Retry-After is asked again.
func (s *Service) getPage(ctx context.Context, cred *credential.Credential, tok, url string, limit int64, w *bytes.Buffer) (egress.Download, string, error) {
	timeout := s.Config.FetchTimeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	o := egress.DownloadOptions{MaxBytes: limit, Timeout: timeout, MinRate: 1}
	refreshed := false
	for attempt := 0; ; attempt++ {
		w.Reset()
		if cred != nil {
			o.Header = http.Header{"Authorization": {"Bearer " + tok}}
		}
		d, err := s.Fetch.Download(ctx, url, o, w)
		var ae *egress.AuthError
		if cred != nil && !refreshed && errors.As(err, &ae) && ae.Status == http.StatusUnauthorized {
			refreshed = true
			cred.Invalidate(tok)
			if tok, err = cred.Token(ctx); err != nil {
				return d, tok, err
			}
			continue
		}
		var re *egress.RetryError
		if !errors.As(err, &re) || !re.Given || re.After > maxRetryAfter || attempt >= fetchRetries {
			return d, tok, err
		}
		select {
		case <-ctx.Done():
			return d, tok, ctx.Err()
		case <-time.After(re.After):
		}
	}
}

// probeKista reads a repository mirror's -/names once, its first page: whether its remote is a kista,
// whose names "*" takes (spec 0039). A failure to read it is ErrSourceFetch (the API's 400 still).
func (s *Service) probeKista(ctx context.Context, tenant string, u store.Upstream) (bool, error) {
	if u.Kind != store.UpstreamRepo || u.Mode == store.ModeBundle {
		return false, nil
	}
	fail := func(err error) (bool, error) {
		return false, fmt.Errorf("%w: %w: reading the source's names: %w", ErrSourceFetch, store.ErrInvalid, err)
	}
	cred, tok, err := s.token(ctx, tenant, u)
	if err != nil {
		return fail(err)
	}
	var buf bytes.Buffer
	_, _, err = s.getPage(ctx, cred, tok, s.prefix(u)+"/-/names", maxNamesPage, &buf)
	switch {
	case errors.Is(err, egress.ErrNotFound):
		return false, nil
	case err != nil:
		return fail(err)
	}
	var ans struct {
		API   *int      `json:"api"`
		Names *[]string `json:"names"`
	}
	if json.Unmarshal(buf.Bytes(), &ans) != nil || ans.API == nil || ans.Names == nil {
		return false, nil
	}
	if *ans.API > 1 { // spec 0046: a kista this one cannot read yet
		return fail(errNewerAPI)
	}
	return true, nil
}
