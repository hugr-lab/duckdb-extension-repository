package bundle

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

// Formats and limits (spec 0014).
const (
	PlanFormat     = "kista-bundle-plan/v1"
	ManifestFormat = "kista-bundle/v1"
	// ManifestFormatV2 is a manifest carrying revocations (spec 0039): written only then, and only
	// for a plan that accepts them, so an older site imports every bundle it asked for as before.
	ManifestFormatV2 = "kista-bundle/v2"
	// MaxRevocations bounds the revocations a source carries (spec 0039).
	MaxRevocations = 10000

	MaxManifest  = 64 << 20 // bytes, also a plan's
	MaxCells     = 100000
	MaxFiles     = 50000
	MaxWellKnown = 64 << 10
	MaxETag      = 256
	MaxDetail    = 1000
	MaxExporter  = 256
	// MaxLicenses bounds the licences a source carries (spec 0021); MaxHolder a plan's expected
	// licence holder, as a licence's sub.
	MaxLicenses = 1000
	MaxHolder   = 128
	// FutureSkew is how far past the importing host's clock a manifest's created_at may be.
	FutureSkew = 10 * time.Minute
)

// Cell outcomes in a manifest.
const (
	Fetched   = "fetched"   // the cell's file is in the bundle
	Unchanged = "unchanged" // the plan's body_hash: no file
	Missing   = "missing"
	Rejected  = "rejected"
)

// MaxGzip is the largest gzip entry a file of n bytes may come in: deflate's stored blocks and a
// header's optional fields leave far less overhead.
func MaxGzip(n int64) int64 { return n + n/64 + 64<<10 }

// ErrInvalid is a plan or manifest that breaks the format.
var ErrInvalid = errors.New("bundle: invalid")

// ErrNewer is a plan or a manifest in a format above the ones this binary reads (spec 0046): it is
// refused whole, the manifest binding every file, and the error says which side to upgrade. It
// wraps into ErrInvalid.
var ErrNewer = errors.New("a newer format")

// Plan is what a site asks for (spec 0014, The plan): its bundle-mode upstreams' sources and cells.
type Plan struct {
	Format     string       `json:"format"`
	CreatedAt  time.Time    `json:"created_at"`
	Tenant     string       `json:"tenant"`
	BundleKeys []string     `json:"bundle_keys"`
	Sources    []PlanSource `json:"sources"`
	// Licenses asks for the licences of the names whose files come (spec 0021), of LicenseHolder
	// only when it is set: a licence's sub.
	Licenses      bool   `json:"licenses,omitempty"`
	LicenseHolder string `json:"license_holder,omitempty"`
	// AcceptsRevocations says the site takes a source's revocations (spec 0039): only then may a
	// bundle carry them. Spec 0053 phase 5b-1: no site writes it any more, and an export carries none
	// whatever a plan says (the member stays for the format until phase 6c).
	AcceptsRevocations bool `json:"accepts_revocations,omitempty"`
}

// LeftOut is a source a reader leaves out of a manifest (spec 0046): one of a package type this
// binary does not know. Nothing of it is read; the rest of the bundle is taken.
type LeftOut struct {
	Kind        string `json:"kind"`
	Prefix      string `json:"prefix,omitempty"`
	PackageType string `json:"package_type"`
	Cells       int    `json:"cells"`
}

// PlanSource is one source: a kind, and for a repository its normalised prefix and pinned keys.
type PlanSource struct {
	Kind string `json:"kind"`
	// PackageType is the source's package type (spec 0034): omitted (and required omitted) for
	// duckdb_extension, so every importer and exporter reads an extension plan as before.
	PackageType string     `json:"package_type,omitempty"`
	Prefix      string     `json:"prefix,omitempty"`
	Keys        []string   `json:"keys,omitempty"`
	Cells       []PlanCell `json:"cells"`
}

// PlanCell is a cell the site wants, with the extension versions it accepts (none: any) and, when
// it holds the cell, what it holds.
type PlanCell struct {
	DuckDBVersion string   `json:"duckdb_version"`
	Platform      string   `json:"platform"`
	Name          string   `json:"name"`
	Versions      []string `json:"versions"`
	ETag          string   `json:"etag,omitempty"`
	BodyHash      string   `json:"body_hash,omitempty"`
}

// Manifest is a bundle's kista-bundle.json.
type Manifest struct {
	Format    string    `json:"format"`
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Exporter  Exporter  `json:"exporter"`
	Plan      PlanRef   `json:"plan"`
	Sources   []Source  `json:"sources"`
	// LeftOut are the sources Validate took out of Sources (spec 0046): of a package type this
	// binary does not know. Never written.
	LeftOut []LeftOut `json:"-"`
}

// Exporter names the exporting kista, for the record only.
type Exporter struct {
	Version   string `json:"version"`
	PublicURL string `json:"public_url"`
}

// PlanRef is the plan a bundle answers.
type PlanRef struct {
	Tenant    string    `json:"tenant"`
	CreatedAt time.Time `json:"created_at"`
	SHA256    string    `json:"sha256"`
	// the plan's licence request, so that the site, which keeps no plan, checks the holder
	Licenses      bool   `json:"licenses,omitempty"`
	LicenseHolder string `json:"license_holder,omitempty"`
}

// Source is one source's cells, and for a repository its .well-known file.
type Source struct {
	Kind string `json:"kind"`
	// PackageType is the source's package type (spec 0034): omitted (and required omitted) for
	// duckdb_extension; a source of a type the importer does not know is left out (spec 0046).
	PackageType string   `json:"package_type,omitempty"`
	Prefix      string   `json:"prefix,omitempty"`
	WellKnown   *FileRef `json:"well_known,omitempty"`
	Cells       []Cell   `json:"cells"`
	// Licenses are the exporting tenant's licences of names whose files the source carries, by
	// name (spec 0021): a repository source's, when the plan asks.
	Licenses []License `json:"licenses,omitempty"`
	// Revocations are the exporting channel's revoked rows of the source's names (spec 0039), as
	// its -/revocations route shows them, by (name, version, platform, body hash): only for a plan
	// that accepts them, in a v2 manifest. Spec 0053 phase 5b-1: an export writes none, and an import
	// never applies them (the member stays for the format until phase 6c).
	Revocations []Revocation `json:"revocations,omitempty"`
}

// unread decodes, of a source of a package type this binary does not know (spec 0046), only what
// names it: its kind, prefix and type, and how many cells it lists. Whatever else it holds, in
// whatever shape a later release gave it, is not read. ok is false for a source this binary reads.
func unread(b []byte) (kind, prefix, typ string, cells int, ok bool, err error) {
	var head struct {
		Kind        string          `json:"kind"`
		PackageType string          `json:"package_type"`
		Prefix      string          `json:"prefix"`
		Cells       json.RawMessage `json:"cells"`
	}
	if err := json.Unmarshal(b, &head); err != nil {
		return "", "", "", 0, false, err
	}
	if !UnknownType(head.PackageType) {
		return "", "", "", 0, false, nil
	}
	var list []json.RawMessage
	_ = json.Unmarshal(head.Cells, &list) // cells of another shape count as none
	return head.Kind, head.Prefix, head.PackageType, len(list), true, nil
}

// UnmarshalJSON reads a manifest's source; one of a package type this binary does not know keeps
// its name only (spec 0046).
func (s *Source) UnmarshalJSON(b []byte) error {
	kind, prefix, typ, cells, ok, err := unread(b)
	if err != nil {
		return err
	}
	if !ok {
		type known Source
		return json.Unmarshal(b, (*known)(s))
	}
	*s = Source{Kind: kind, Prefix: prefix, PackageType: typ, Cells: make([]Cell, cells)}
	return nil
}

// UnmarshalJSON reads a plan's source; one of a package type this binary does not know keeps its
// name only (spec 0046).
func (s *PlanSource) UnmarshalJSON(b []byte) error {
	kind, prefix, typ, cells, ok, err := unread(b)
	if err != nil {
		return err
	}
	if !ok {
		type known PlanSource
		return json.Unmarshal(b, (*known)(s))
	}
	*s = PlanSource{Kind: kind, Prefix: prefix, PackageType: typ, Cells: make([]PlanCell, cells)}
	return nil
}

// Revocation is a revoked release a bundle carries (spec 0039): no source label of the exporter's.
type Revocation struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Platform string `json:"platform"`
	BodyHash string `json:"body_hash"`
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
}

func (r Revocation) key() [4]string { return [4]string{r.Name, r.Version, r.Platform, r.BodyHash} }

// License is a licence a bundle carries: the token as the exporting kista stored it.
type License struct {
	Name  string `json:"name"`
	Token string `json:"token"`
}

// FileRef names an entry by path, hash and size.
type FileRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Cell is one cell's outcome on the exporting side.
type Cell struct {
	DuckDBVersion string    `json:"duckdb_version"`
	Platform      string    `json:"platform"`
	Name          string    `json:"name"`
	Outcome       string    `json:"outcome"`
	File          string    `json:"file,omitempty"`          // fetched: files/<sha256>.gz
	SHA256        string    `json:"sha256,omitempty"`        // fetched: of the inflated file (body ‖ signature)
	Size          int64     `json:"size,omitempty"`          // fetched: the gzip entry's size
	InflatedSize  int64     `json:"inflated_size,omitempty"` // fetched
	BodyHash      string    `json:"body_hash,omitempty"`     // fetched, unchanged: spec 0002's composite hash
	ETag          string    `json:"etag,omitempty"`
	FetchedAt     time.Time `json:"fetched_at,omitzero"` // fetched, unchanged: last confirmed at the source
	Authenticated bool      `json:"authenticated,omitempty"`
	Detail        string    `json:"detail,omitempty"` // missing, rejected
}

var (
	hexRE    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	fpRE     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	uuid7RE  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	filePath = regexp.MustCompile(`^files/[0-9a-f]{64}\.gz$`)
	wkPath   = regexp.MustCompile(`^sources/[1-9][0-9]{0,4}/well-known\.json$`)
	tokenRE  = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)
)

// Decode decodes a plan or a manifest (spec 0046): members this binary does not know are
// ignored, under the member-name rule (every name [a-z0-9_]{1,64}, none twice in its object, so no
// two names can mean one field); trailing data is refused. A plan or a manifest in a format above
// the ones this binary reads is ErrNewer, said before anything of it is read.
func Decode(data []byte, v any) error {
	if len(data) > MaxManifest {
		return fmt.Errorf("%w: over %d bytes", ErrInvalid, MaxManifest)
	}
	if err := info.MemberNames(data); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	switch v.(type) {
	case *Plan:
		if err := newerFormat(data, PlanFormat, "the plan's writer"); err != nil {
			return err
		}
	case *Manifest:
		if err := newerFormat(data, ManifestFormatV2, "the bundle's writer"); err != nil {
			return err
		}
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if _, err := d.Token(); err != io.EOF {
		return fmt.Errorf("%w: data after the document", ErrInvalid)
	}
	return nil
}

var formatRE = regexp.MustCompile(`^([a-z-]+)/v([1-9][0-9]{0,8})$`)

// newerFormat reports a document whose format is of highest's family and above it. The side to
// upgrade is the one reading (an importer, an exporter, kista bundle sign or inspect), whichever it
// is: the message names it as "this kista".
func newerFormat(data []byte, highest, writer string) error {
	var head struct {
		Format string `json:"format"`
	}
	if json.Unmarshal(data, &head) != nil {
		return nil // the decoding says why
	}
	got, top := formatRE.FindStringSubmatch(head.Format), formatRE.FindStringSubmatch(highest)
	if got == nil || got[1] != top[1] {
		return nil // not this family: the validation refuses it
	}
	n, _ := strconv.Atoi(got[2])
	if m, _ := strconv.Atoi(top[2]); n <= m {
		return nil
	}
	return fmt.Errorf("%w: %w: format %s, and this kista reads up to %s: this kista is older than %s; upgrade this kista",
		ErrInvalid, ErrNewer, head.Format, highest, writer)
}

// Text strips control and format characters and bounds s to n bytes: export reasons and the
// exporter are shown and stored as data.
func Text(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	for len(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// ValidPrefix checks a repository source's prefix is in kista's normalised form: https, lower-case
// scheme and host, no default port, no user info, query, fragment, dot segments or trailing slash.
func ValidPrefix(p string) error {
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		u.RawPath != "" || strings.Contains(p, "#") || strings.ToLower(u.Host) != u.Host || u.Port() == "443" ||
		strings.HasSuffix(p, "/") || strings.Contains("/"+u.Path+"/", "/./") || strings.Contains("/"+u.Path+"/", "/../") ||
		strings.Contains(u.Path, "//") {
		return fmt.Errorf("%w: prefix %q is not a normalised https prefix", ErrInvalid, p)
	}
	return nil
}

func validKind(k string) bool {
	return k == store.UpstreamCore || k == store.UpstreamCommunity || k == store.UpstreamRepo
}

// sourceKey orders and identifies sources: kind, then prefix.
func sourceKey(kind, prefix string) string { return kind + "\x00" + prefix }

// checkSourceType checks a source's package type (spec 0034): omitted for duckdb_extension (one
// encoding, so an older importer reads the same bundle). Every source kind is DuckDB's today, so
// another type this binary knows has no source here either. A type it does not know is not an
// error (spec 0046): UnknownType reports it, and the source is left out by itself.
func checkSourceType(t string) error {
	switch {
	case t == "" || UnknownType(t):
		return nil
	case t == pkgtype.DuckDBExtension:
		return fmt.Errorf("%w: package_type %s is omitted", ErrInvalid, t)
	}
	return fmt.Errorf("%w: a source of package type %s: every source kind here serves DuckDB extensions", ErrInvalid, t)
}

// UnknownType reports a source's package type this binary does not know (spec 0046): the source is
// left out of an export or an import with a problem, and nothing of it is read.
func UnknownType(t string) bool { return t != "" && !pkgtype.Known(t) }

// checkUnread bounds what is shown of a source that is left out: its kind, prefix and type, as text.
func checkUnread(kind, prefix, typ string) error {
	for _, x := range []string{kind, prefix, typ} {
		if len(x) > MaxDetail || Text(x, MaxDetail) != x {
			return fmt.Errorf("%w: a source of package type %q: its kind, prefix and type are at most %d bytes of printable text",
				ErrInvalid, Text(typ, 64), MaxDetail)
		}
	}
	return nil
}

func checkSource(kind, prefix string, keys []string) error {
	if !validKind(kind) {
		return fmt.Errorf("%w: source kind %q", ErrInvalid, kind)
	}
	if kind == store.UpstreamRepo {
		if err := ValidPrefix(prefix); err != nil {
			return err
		}
	} else if prefix != "" || len(keys) > 0 {
		return fmt.Errorf("%w: a %s source takes no prefix or keys", ErrInvalid, kind)
	}
	for _, k := range keys {
		if !fpRE.MatchString(k) {
			return fmt.Errorf("%w: key fingerprint %q", ErrInvalid, k)
		}
	}
	return nil
}

func checkCellKey(v, p, n string) error {
	if err := release.ValidDuckDBVersion(v); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := release.ValidPlatform(p); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := release.ValidName(n); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return nil
}

// Validate checks a plan's grammar and limits (spec 0009's grammars): a plan is input, whoever
// wrote it.
func (p *Plan) Validate() error {
	if p.Format != PlanFormat {
		return fmt.Errorf("%w: plan format %q", ErrInvalid, p.Format)
	}
	if p.CreatedAt.IsZero() {
		return fmt.Errorf("%w: the plan has no created_at", ErrInvalid)
	}
	if err := store.ValidName(p.Tenant); err != nil {
		return fmt.Errorf("%w: tenant: %w", ErrInvalid, err)
	}
	if len(p.BundleKeys) == 0 || len(p.BundleKeys) > 10 {
		return fmt.Errorf("%w: a plan lists 1 to 10 bundle keys", ErrInvalid)
	}
	for _, k := range p.BundleKeys {
		if !fpRE.MatchString(k) {
			return fmt.Errorf("%w: bundle key %q", ErrInvalid, k)
		}
	}
	if err := checkHolder(p.Licenses, p.LicenseHolder); err != nil {
		return err
	}
	seen, cells := map[string]bool{}, 0
	for i, s := range p.Sources {
		unread := UnknownType(s.PackageType) // spec 0046: the exporter leaves it out; nothing of it is read
		if unread {
			if err := checkUnread(s.Kind, s.Prefix, s.PackageType); err != nil {
				return err
			}
		} else {
			if err := checkSource(s.Kind, s.Prefix, s.Keys); err != nil {
				return err
			}
			if err := checkSourceType(s.PackageType); err != nil {
				return err
			}
			if s.Kind == store.UpstreamRepo && len(s.Keys) == 0 {
				return fmt.Errorf("%w: repository source %s pins no key", ErrInvalid, s.Prefix)
			}
		}
		k := sourceKey(s.Kind, s.Prefix)
		if seen[k] {
			return fmt.Errorf("%w: source %s %s twice", ErrInvalid, s.Kind, s.Prefix)
		}
		if i > 0 && k < sourceKey(p.Sources[i-1].Kind, p.Sources[i-1].Prefix) {
			return fmt.Errorf("%w: sources out of canonical order", ErrInvalid)
		}
		seen[k] = true
		if unread {
			if cells += len(s.Cells); cells > MaxCells {
				return fmt.Errorf("%w: over %d cells", ErrInvalid, MaxCells)
			}
			continue
		}
		cellSeen := map[[3]string]bool{}
		for _, c := range s.Cells {
			if cells++; cells > MaxCells {
				return fmt.Errorf("%w: over %d cells", ErrInvalid, MaxCells)
			}
			if err := checkCellKey(c.DuckDBVersion, c.Platform, c.Name); err != nil {
				return err
			}
			ck := [3]string{c.DuckDBVersion, c.Platform, c.Name}
			if cellSeen[ck] {
				return fmt.Errorf("%w: cell %v twice in a source", ErrInvalid, ck)
			}
			cellSeen[ck] = true
			for _, v := range c.Versions {
				if err := release.ValidExtVersion(v); err != nil {
					return fmt.Errorf("%w: %w", ErrInvalid, err)
				}
			}
			if len(c.ETag) > MaxETag || c.BodyHash != "" && !hexRE.MatchString(c.BodyHash) {
				return fmt.Errorf("%w: cell %v: etag or body_hash", ErrInvalid, ck)
			}
		}
	}
	return nil
}

// Validate checks a manifest before anything else (spec 0014, The bundle). now is the importing
// host's clock, for the future-skew rule; zero skips it (the export, inspect without a clock).
func (m *Manifest) Validate(now time.Time) error {
	if m.Format != ManifestFormat && m.Format != ManifestFormatV2 {
		return fmt.Errorf("%w: manifest format %q", ErrInvalid, m.Format)
	}
	if !uuid7RE.MatchString(m.ID) {
		return fmt.Errorf("%w: id %q is not a UUIDv7", ErrInvalid, m.ID)
	}
	if m.CreatedAt.IsZero() || m.Plan.CreatedAt.IsZero() {
		return fmt.Errorf("%w: created_at", ErrInvalid)
	}
	if !now.IsZero() && m.CreatedAt.After(now.Add(FutureSkew)) {
		return fmt.Errorf("%w: created_at %s is in the future", ErrInvalid, m.CreatedAt.Format(time.RFC3339))
	}
	if len(m.Exporter.Version) > MaxExporter || len(m.Exporter.PublicURL) > MaxExporter ||
		Text(m.Exporter.Version, MaxExporter) != m.Exporter.Version || Text(m.Exporter.PublicURL, MaxExporter) != m.Exporter.PublicURL {
		return fmt.Errorf("%w: exporter: at most %d bytes of printable text each", ErrInvalid, MaxExporter)
	}
	if err := store.ValidName(m.Plan.Tenant); err != nil {
		return fmt.Errorf("%w: plan tenant: %w", ErrInvalid, err)
	}
	if !hexRE.MatchString(m.Plan.SHA256) {
		return fmt.Errorf("%w: plan sha256", ErrInvalid)
	}
	if err := checkHolder(m.Plan.Licenses, m.Plan.LicenseHolder); err != nil {
		return err
	}
	seen, cells := map[string]bool{}, 0
	files := map[string]Cell{}
	wk := map[string]bool{}
	// spec 0046: a source of a package type this binary does not know is left out by itself: nothing
	// of it is read, and its entries are read through as any the manifest does not name
	for i, s := range m.Sources {
		k := sourceKey(s.Kind, s.Prefix)
		if seen[k] {
			return fmt.Errorf("%w: source %s %s twice", ErrInvalid, Text(s.Kind, 64), Text(s.Prefix, 256))
		}
		if i > 0 && k < sourceKey(m.Sources[i-1].Kind, m.Sources[i-1].Prefix) {
			return fmt.Errorf("%w: sources out of canonical order", ErrInvalid)
		}
		seen[k] = true
		if UnknownType(s.PackageType) {
			if err := checkUnread(s.Kind, s.Prefix, s.PackageType); err != nil {
				return err
			}
			if cells += len(s.Cells); cells > MaxCells {
				return fmt.Errorf("%w: over %d cells", ErrInvalid, MaxCells)
			}
			m.LeftOut = append(m.LeftOut, LeftOut{Kind: s.Kind, Prefix: s.Prefix, PackageType: s.PackageType, Cells: len(s.Cells)})
		}
	}
	if len(m.LeftOut) > 0 {
		m.Sources = slices.DeleteFunc(slices.Clone(m.Sources), func(s Source) bool { return UnknownType(s.PackageType) })
	}
	for _, s := range m.Sources {
		if err := checkSource(s.Kind, s.Prefix, nil); err != nil {
			return err
		}
		if err := checkSourceType(s.PackageType); err != nil {
			return err
		}
		switch {
		case s.Kind == store.UpstreamRepo && s.WellKnown == nil:
			return fmt.Errorf("%w: repository source %s carries no .well-known file", ErrInvalid, s.Prefix)
		case s.Kind != store.UpstreamRepo && s.WellKnown != nil:
			return fmt.Errorf("%w: a %s source carries no .well-known file", ErrInvalid, s.Kind)
		case s.WellKnown != nil:
			w := s.WellKnown
			if !wkPath.MatchString(w.Path) || wk[w.Path] || !hexRE.MatchString(w.SHA256) || w.Size <= 0 || w.Size > MaxWellKnown {
				return fmt.Errorf("%w: well_known of %s", ErrInvalid, s.Prefix)
			}
			wk[w.Path] = true
		}
		cellSeen := map[[3]string]bool{}
		for _, c := range s.Cells {
			if cells++; cells > MaxCells {
				return fmt.Errorf("%w: over %d cells", ErrInvalid, MaxCells)
			}
			if err := checkCellKey(c.DuckDBVersion, c.Platform, c.Name); err != nil {
				return err
			}
			ck := [3]string{c.DuckDBVersion, c.Platform, c.Name}
			if cellSeen[ck] {
				return fmt.Errorf("%w: cell %v twice in a source", ErrInvalid, ck)
			}
			cellSeen[ck] = true
			if err := c.validate(); err != nil {
				return fmt.Errorf("%w: cell %v: %w", ErrInvalid, ck, err)
			}
			if !KnownOutcome(c.Outcome) {
				continue
			}
			// fetched_at guards a cell against older builds at the site: never after the bundle itself
			if c.FetchedAt.After(m.CreatedAt) {
				return fmt.Errorf("%w: cell %v: fetched_at is after the manifest's created_at", ErrInvalid, ck)
			}
			// DuckDB's repositories need no credential: only a repository source is authenticated
			if c.Authenticated && s.Kind != store.UpstreamRepo {
				return fmt.Errorf("%w: cell %v: a %s cell is never authenticated", ErrInvalid, ck, s.Kind)
			}
			if c.Outcome == Fetched {
				if prev, ok := files[c.File]; ok && (prev.Size != c.Size || prev.InflatedSize != c.InflatedSize || prev.BodyHash != c.BodyHash) {
					return fmt.Errorf("%w: file %s referenced with different sizes", ErrInvalid, c.File)
				}
				files[c.File] = c
			}
		}
		if err := s.validateLicenses(m.Plan.Licenses); err != nil {
			return err
		}
		if err := s.validateRevocations(m.Format, cellSeen); err != nil {
			return err
		}
	}
	if len(files) > MaxFiles {
		return fmt.Errorf("%w: over %d files", ErrInvalid, MaxFiles)
	}
	return nil
}

// validateRevocations checks a source's revocations (spec 0039): only in a v2 manifest, at most
// MaxRevocations, in canonical order, each of a name the source's cells name, a version, platform,
// body hash of their grammars; a state and a reason of at most MaxDetail bytes (any state: spec
// 0046). Spec 0053 phase 5b-1: the import never applies them.
func (s Source) validateRevocations(format string, cells map[[3]string]bool) error {
	if len(s.Revocations) == 0 {
		return nil
	}
	if format != ManifestFormatV2 {
		return fmt.Errorf("%w: a %s manifest carries no revocations", ErrInvalid, format)
	}
	if len(s.Revocations) > MaxRevocations {
		return fmt.Errorf("%w: source %s carries over %d revocations", ErrInvalid, s.Prefix, MaxRevocations)
	}
	names := map[string]bool{}
	for k := range cells {
		names[k[2]] = true
	}
	for i, r := range s.Revocations {
		switch {
		case !names[r.Name]:
			return fmt.Errorf("%w: revocation of %s: no cell of the source names it", ErrInvalid, r.Name)
		case release.ValidExtVersion(r.Version) != nil, release.ValidPlatform(r.Platform) != nil, !hexRE.MatchString(r.BodyHash):
			return fmt.Errorf("%w: revocation of %s: version, platform or body_hash", ErrInvalid, r.Name)
		case r.State == "" || len(r.State) > MaxDetail:
			// withdrawn, blocked or yanked; any other word is a later release's, taken as a yank (spec 0046)
			return fmt.Errorf("%w: revocation of %s: its state is 1 to %d bytes", ErrInvalid, r.Name, MaxDetail)
		case len(r.Reason) > MaxDetail:
			return fmt.Errorf("%w: revocation of %s: a reason over %d bytes", ErrInvalid, r.Name, MaxDetail)
		case i > 0 && !keyLess(s.Revocations[i-1].key(), r.key()):
			return fmt.Errorf("%w: revocations out of canonical order", ErrInvalid)
		}
	}
	return nil
}

func keyLess(a, b [4]string) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// checkHolder checks a plan's licence request: a holder only with licences, as a licence's sub.
func checkHolder(licenses bool, holder string) error {
	if holder == "" {
		return nil
	}
	if !licenses {
		return fmt.Errorf("%w: license_holder without licenses", ErrInvalid)
	}
	if len(holder) > MaxHolder || Text(holder, MaxHolder) != holder {
		return fmt.Errorf("%w: license_holder: at most %d bytes of printable text", ErrInvalid, MaxHolder)
	}
	return nil
}

// validateLicenses checks a source's licences: only when the plan asked, a repository source's, by
// name in order, each of a name whose file the source carries or the site holds, each a compact
// token within a licence's size. The token's claims are the import's to check.
func (s Source) validateLicenses(asked bool) error {
	if len(s.Licenses) == 0 {
		return nil
	}
	switch {
	case !asked:
		return fmt.Errorf("%w: source %s carries licences the plan did not ask for", ErrInvalid, s.Prefix)
	case s.Kind != store.UpstreamRepo:
		return fmt.Errorf("%w: a %s source carries no licences", ErrInvalid, s.Kind)
	case len(s.Licenses) > MaxLicenses:
		return fmt.Errorf("%w: source %s carries over %d licences", ErrInvalid, s.Prefix, MaxLicenses)
	}
	held := map[string]bool{}
	for _, c := range s.Cells {
		// a cell in an outcome this binary does not know may be one that carries the name's files
		if c.Outcome == Fetched || c.Outcome == Unchanged || !KnownOutcome(c.Outcome) {
			held[c.Name] = true
		}
	}
	for i, l := range s.Licenses {
		if err := release.ValidName(l.Name); err != nil {
			return fmt.Errorf("%w: licence: %w", ErrInvalid, err)
		}
		if i > 0 && l.Name <= s.Licenses[i-1].Name {
			return fmt.Errorf("%w: source %s: licences out of order or twice (%s)", ErrInvalid, s.Prefix, l.Name)
		}
		if !held[l.Name] {
			return fmt.Errorf("%w: source %s carries a licence of %s without its files", ErrInvalid, s.Prefix, l.Name)
		}
		if len(l.Token) > license.MaxSize || !tokenRE.MatchString(l.Token) {
			return fmt.Errorf("%w: source %s: the licence of %s is not a compact token of at most %d bytes", ErrInvalid, s.Prefix, l.Name, license.MaxSize)
		}
	}
	return nil
}

func (c Cell) validate() error {
	if !KnownOutcome(c.Outcome) {
		// an outcome this binary does not know is this cell's problem at the import, not the
		// manifest's (spec 0046): nothing more of the cell is read, whatever its other members
		// became there
		if c.Outcome == "" || len(c.Outcome) > 64 || Text(c.Outcome, 64) != c.Outcome {
			return errors.New("its outcome is 1 to 64 bytes of printable text")
		}
		return nil
	}
	if len(c.ETag) > MaxETag || Text(c.ETag, MaxETag) != c.ETag || len(c.Detail) > MaxDetail || Text(c.Detail, MaxDetail) != c.Detail {
		return errors.New("etag or detail")
	}
	if c.BodyHash != "" && !hexRE.MatchString(c.BodyHash) {
		return errors.New("body_hash")
	}
	hasFile := c.File != "" || c.SHA256 != "" || c.Size != 0 || c.InflatedSize != 0
	switch c.Outcome {
	case Fetched:
		if !filePath.MatchString(c.File) || c.File != "files/"+c.SHA256+".gz" || c.Size <= 0 || c.InflatedSize <= 256 ||
			c.BodyHash == "" || c.FetchedAt.IsZero() {
			return errors.New("a fetched cell names its file, hash, sizes, body_hash and fetched_at")
		}
		// gzip never needs to be much larger than what it holds: an entry padded with empty blocks
		// would hold an import's leases for nothing
		if c.Size > MaxGzip(c.InflatedSize) {
			return errors.New("the gzip entry is far larger than the file it holds")
		}
	case Unchanged:
		if hasFile || c.BodyHash == "" || c.FetchedAt.IsZero() {
			return errors.New("an unchanged cell carries its body_hash and fetched_at, and no file")
		}
	case Missing, Rejected:
		if hasFile || c.BodyHash != "" || c.Authenticated {
			return errors.New("a missing or rejected cell carries no file")
		}
	}
	return nil
}

// KnownOutcome reports whether a cell's outcome is one this binary reads.
func KnownOutcome(o string) bool {
	return o == Fetched || o == Unchanged || o == Missing || o == Rejected
}

// fileKey orders files: by source, then name, platform and the lowest DuckDB version among the
// cells each file fills.
type fileKey struct {
	source         int
	name, platform string
	version        string
	path           string
}

// FileOrder returns the manifest's files in canonical order, each once.
func (m *Manifest) FileOrder() []string {
	keys := map[string]*fileKey{}
	for si, s := range m.Sources {
		for _, c := range s.Cells {
			if c.Outcome != Fetched {
				continue
			}
			k, ok := keys[c.File]
			if !ok {
				keys[c.File] = &fileKey{si, c.Name, c.Platform, c.DuckDBVersion, c.File}
				continue
			}
			if si < k.source || si == k.source && release.CompareVersions(c.DuckDBVersion, k.version) < 0 {
				k.source, k.name, k.platform, k.version = si, c.Name, c.Platform, c.DuckDBVersion
			}
		}
	}
	all := make([]*fileKey, 0, len(keys))
	for _, k := range keys {
		all = append(all, k)
	}
	slices.SortFunc(all, func(a, b *fileKey) int {
		switch {
		case a.source != b.source:
			return a.source - b.source
		case a.name != b.name:
			return strings.Compare(a.name, b.name)
		case a.platform != b.platform:
			return strings.Compare(a.platform, b.platform)
		case a.version != b.version:
			return release.CompareVersions(a.version, b.version)
		}
		return strings.Compare(a.path, b.path)
	})
	out := make([]string, len(all))
	for i, k := range all {
		out[i] = k.path
	}
	return out
}

// Canonical sorts sources by (kind, prefix) and cells by (name, platform, DuckDB version), the
// order the export writes and validation expects.
func Canonical(sources []Source) {
	slices.SortFunc(sources, func(a, b Source) int {
		return strings.Compare(sourceKey(a.Kind, a.Prefix), sourceKey(b.Kind, b.Prefix))
	})
	for _, s := range sources {
		slices.SortFunc(s.Cells, func(a, b Cell) int {
			if c := strings.Compare(a.Name, b.Name); c != 0 {
				return c
			}
			if c := strings.Compare(a.Platform, b.Platform); c != 0 {
				return c
			}
			return release.CompareVersions(a.DuckDBVersion, b.DuckDBVersion)
		})
		slices.SortFunc(s.Revocations, func(a, b Revocation) int {
			switch ka, kb := a.key(), b.key(); {
			case keyLess(ka, kb):
				return -1
			case keyLess(kb, ka):
				return 1
			}
			return 0
		})
	}
}
