package app

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/audit"
	"github.com/hugr-lab/duckdb-extension-repository/internal/audit/sinks"
	"github.com/hugr-lab/duckdb-extension-repository/internal/config"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keysource"
	"github.com/hugr-lab/duckdb-extension-repository/internal/secretfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// EventSinks builds the configured sinks' senders (spec 0010): OTLP through an egress client with
// the sink's own allowlist added to egress.allow, JSON lines to stdout or a file.
func EventSinks(cfg config.Config, instance string) ([]sinks.Sink, error) {
	ev := cfg.EventSettings()
	var out []sinks.Sink
	for _, s := range ev.Sinks {
		sk := sinks.Sink{Name: s.Name, Selection: sinks.SelectionOf(s), Unmasked: s.Unmasked}
		switch s.Kind {
		case "otlp":
			c, err := egressWith(cfg, s.Allow, cmp.Or(s.Timeout, 10*time.Second), nil)
			if err != nil {
				return nil, fmt.Errorf("app: events sink %s: %w", s.Name, err)
			}
			h, err := headersFile(s.HeadersFile)
			if err != nil {
				return nil, fmt.Errorf("app: events sink %s: %w", s.Name, err)
			}
			sk.Sender = &sinks.OTLP{URL: s.URL, Client: c, Header: h, Resource: ev.Resource, Version: Version, Instance: instance}
		case "jsonl":
			sk.Sender = &sinks.JSONL{Path: s.Path, MaxSize: int64(s.MaxSize), Keep: s.Keep}
		}
		out = append(out, sk)
	}
	return out, nil
}

// headersFile reads "Name: value" lines (blank lines and # comments skipped); errors never carry
// a value.
func headersFile(path string) (http.Header, error) {
	h := http.Header{}
	if path == "" {
		return h, nil
	}
	b, err := secretfile.Read(path, secretfile.Secret, secretfile.SmallLimit)
	if err != nil {
		return nil, fmt.Errorf("headers_file: %w", err)
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" || strings.ContainsAny(k, " \t") || strings.ContainsAny(v, "\r\n") {
			return nil, fmt.Errorf("headers_file line %d is not Name: value", n)
		}
		ck := textproto.CanonicalMIMEHeaderKey(k)
		if ck == "Content-Type" || ck == "Content-Length" || ck == "Host" {
			return nil, fmt.Errorf("headers_file line %d sets %s", n, ck)
		}
		h.Add(ck, v)
	}
	return h, sc.Err()
}

// securitySettings are the configuration sections server.start digests (spec 0010).
func securitySettings(cfg config.Config) map[string]any {
	return map[string]any{"profile": cfg.Profile, "signers": cfg.Signers, "blob": cfg.Blob, "serve": cfg.Serve,
		"egress": cfg.Egress, "auth": cfg.Auth, "publish": cfg.Publish, "publishers": cfg.Publishers, "upstreams": cfg.Upstreams, "events": cfg.Events,
		"statistics": cfg.Statistics, "telemetry": cfg.Telemetry, "tenants": cfg.Tenants, "rotation": cfg.Rotation,
		"limits": map[string]any{"defaults": cfg.Limits, "ceilings": cfg.Limits.Ceilings.Set()}}
}

// ServerStart records server.start: kista's version, the schema level, the digests of the
// security-relevant settings, the names of those changed since the previous start, and the server's
// client key's fingerprint when it was opened (clientKey, spec 0053 phase 5b-4; "" when none or not
// yet); and signer.source.weak for each kubesecret key source (spec 0026).
func ServerStart(ctx context.Context, cfg config.Config, st *store.Store, clientKey string) error {
	digests := map[string]string{}
	for k, v := range securitySettings(cfg) {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		digests[k] = hex.EncodeToString(sum[:8])
	}
	changed := []string{}
	prev, err := st.LastEvent(ctx, audit.ServerTenant, "server.start")
	switch {
	case err == nil:
		var d struct {
			Digests map[string]string `json:"digests"`
		}
		_ = json.Unmarshal([]byte(prev.Data), &d)
		for k, v := range digests {
			if old, ok := d.Digests[k]; ok && old != v { // a section new to the digests is no change
				changed = append(changed, k)
			}
		}
		slices.Sort(changed)
	case errors.Is(err, store.ErrNotFound):
	default:
		return err
	}
	level, err := st.SchemaLevel()
	if err != nil {
		return err
	}
	fields := map[string]any{"version": Version, "schema": level, "digests": digests, "changed": changed}
	if clientKey != "" {
		fields["client_key"] = clientKey
	}
	e, err := st.NewEvent(ctx, "", "system:serve", "server.start", audit.OK, "server", fields)
	if err != nil {
		return err
	}
	events := []store.Event{e}
	// spec 0026: a source weaker than a vault or a KMS, recorded at every start, once per source, so
	// an auditor finds it without reading the configuration
	for _, s := range cfg.Signers.Sources {
		if s.Kind != "kubesecret" {
			continue
		}
		w, err := st.NewEvent(ctx, "", "system:serve", "signer.source.weak", audit.OK, "source:"+s.Name,
			map[string]any{"source": s.Name, "kind": s.Kind, "protection": keysource.ProtectionKubeSecret})
		if err != nil {
			return err
		}
		events = append(events, w)
	}
	return st.InsertEvents(ctx, events)
}
