// Package repoindex writes the index of a static repository (spec 0050, "A static repository"): a
// tree of signed extension files on a web server or an object store, with no kista behind it. From
// the tree alone it computes each build's info, each name's part and the signed root, in the
// formats of internal/info, so a kista mirrors such a tree as it mirrors another kista.
//
// It reads no server configuration, no database and no previous output, and it signs no extension:
// every extension file must already carry a signature of the one key that signs the root.
package repoindex

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/icon"
	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/statement"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"go.yaml.in/yaml/v3"
)

const (
	// WellKnownPath is the file DuckDB reads a repository's keys from, relative to the tree.
	WellKnownPath = ".well-known/duckdb-extension-repo.json"

	extSuffix = ".duckdb_extension"
	gzSuffix  = ".gz"

	// maxInput bounds a -meta or -revoked file: the operator's own file, bounded against a wrong path
	// only. What the format bounds is each part (info.MaxSize), and that is refused by name.
	maxInput = 64 << 20
)

// Options are one run's inputs.
type Options struct {
	// Dir is the tree: the directory a repository's prefix serves.
	Dir string
	// Signer is the tree's one key: every extension carries its signature, and it signs the root.
	Signer signer.Signer
	// Meta and Revoked are the -meta and -revoked files; "" for none.
	Meta, Revoked string
	// Limits bound the metadata, as a server's metadata settings bound an administrator's write.
	Limits release.MetaLimits
	// MaxBody is the largest extension file read.
	MaxBody int64
	// Now is the root's issued_at; nil is the clock.
	Now func() time.Time
}

// Result is what a run wrote.
type Result struct {
	// Key is the fingerprint of the key that signed the root.
	Key string
	// Names and Builds count what the root lists.
	Names, Builds int
	// Files are the files written, relative to the tree, in the order to upload them: the
	// .well-known file when this run wrote it, artifacts and infos, then parts, the root last.
	Files []string
}

// buildKey is one build: a name has one per (version, platform, body hash), wherever it sits.
type buildKey struct{ version, platform, body string }

func (k buildKey) compare(o buildKey) int {
	return cmp.Or(cmp.Compare(k.version, o.version), cmp.Compare(k.platform, o.platform), cmp.Compare(k.body, o.body))
}

// file is a file to write, relative to the tree.
type file struct {
	rel  string
	data []byte
}

// Run indexes the tree. It checks everything before it writes anything: a refusal leaves the tree as
// it was.
func Run(ctx context.Context, o Options) (Result, error) {
	pub := o.Signer.Public()
	fp := extfile.Fingerprint(pub)
	if fp == "" {
		return Result{}, errors.New("the key is not a channel key (RSA-2048)")
	}
	wellKnown, err := checkWellKnown(o.Dir, pub, fp)
	if err != nil {
		return Result{}, err
	}
	names, err := scan(o.Dir, pub, fp, o.MaxBody)
	if err != nil {
		return Result{}, err
	}
	revoked, err := readRevoked(o.Revoked)
	if err != nil {
		return Result{}, err
	}
	meta, err := readMeta(ctx, o.Meta, o.Limits)
	if err != nil {
		return Result{}, err
	}
	for name, rows := range revoked {
		for _, r := range rows {
			if dirs := names[name][buildKey{r.Version, r.Platform, r.BodyHash}]; len(dirs) > 0 {
				return Result{}, fmt.Errorf("%s: %s %s %s (%s) is revoked and still in the tree, in %s: a build taken back is served at no path",
					o.Revoked, name, r.Version, r.Platform, r.BodyHash, dirs[0])
			}
		}
		if names[name] == nil {
			names[name] = nil // a name with nothing left but what was taken back still has a part
		}
	}
	for name := range meta {
		if _, ok := names[name]; !ok {
			return Result{}, fmt.Errorf("%s: %s: the tree has no build of that name and -revoked no row", o.Meta, name)
		}
	}
	if len(names) == 0 {
		return Result{}, fmt.Errorf("%s holds no extension file (<name>%s or <name>%s%s) in either layout", o.Dir, extSuffix, extSuffix, gzSuffix)
	}

	var artifacts, infos, parts []file
	root := info.Root{V: info.Major, PackageType: pkgtype.DuckDBExtension}
	res := Result{Key: fp}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		part := info.Part{V: info.Major, Name: name, Revoked: revoked[name]}
		if m, ok := meta[name]; ok {
			part.Meta = &m.text
			if m.icon != nil {
				sum := info.Sum(m.icon)
				href := info.ArtifactPath(name, sum)
				part.Icon = &info.Ref{Href: href, SHA256: sum, Size: int64(len(m.icon))}
				artifacts = append(artifacts, file{href, m.icon})
			}
		}
		builds := names[name]
		for _, k := range slices.SortedFunc(maps.Keys(builds), buildKey.compare) {
			body, err := info.Info{V: info.Major, Name: name, Version: k.version, Platform: k.platform, BodyHash: k.body}.Encode()
			if err != nil {
				return Result{}, fmt.Errorf("%s %s %s: its info: %w", name, k.version, k.platform, err)
			}
			hrefs := make([]string, 0, len(builds[k]))
			for _, dir := range builds[k] {
				hrefs = append(hrefs, dir+"/"+name+info.Suffix)
				infos = append(infos, file{hrefs[len(hrefs)-1], body})
			}
			part.Builds = append(part.Builds, info.Build{Version: k.version, Platform: k.platform, BodyHash: k.body,
				Info: info.Sum(body), Href: slices.MinFunc(hrefs, compareHref)})
			res.Builds++
		}
		rel := info.PartPath(name)
		data, err := part.Encode()
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", rel, err)
		}
		parts = append(parts, file{rel, data})
		root.Names = append(root.Names, info.RootName{Name: name, SHA256: info.Sum(data)})
	}
	res.Names = len(root.Names)

	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	root.IssuedAt = statement.Timestamp(now())
	payload, err := root.Payload()
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", info.RootPath, err)
	}
	signed, err := info.SignRoot(ctx, o.Signer, payload)
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", info.RootPath, err)
	}

	var out []file
	if wellKnown != nil {
		out = append(out, file{WellKnownPath, wellKnown})
	}
	byPath := func(a, b file) int { return cmp.Compare(a.rel, b.rel) }
	slices.SortFunc(artifacts, byPath)
	slices.SortFunc(infos, byPath)
	out = append(append(append(out, artifacts...), infos...), parts...) // parts are in name order already
	out = append(out, file{info.RootPath, signed})
	for _, f := range out {
		if err := writeFile(o.Dir, f.rel, f.data); err != nil {
			return Result{}, err
		}
		res.Files = append(res.Files, f.rel)
	}
	return res, nil
}

// compareHref orders the paths one build's info sits at, to choose the one its part names: a
// versioned path before a flat one (a flat path is the next version's tomorrow), then byte order.
func compareHref(a, b string) int {
	return cmp.Or(cmp.Compare(strings.Count(b, "/"), strings.Count(a, "/")), cmp.Compare(a, b))
}

// checkWellKnown checks the tree's .well-known file: it must list the key. It answers the file to
// write when the tree has none.
func checkWellKnown(dir string, pub *rsa.PublicKey, fp string) ([]byte, error) {
	p := filepath.Join(dir, filepath.FromSlash(WellKnownPath))
	data, err := readBounded(p, keys.MaxWellKnown)
	if errors.Is(err, fs.ErrNotExist) {
		pemKey, err := extfile.MarshalPublicKeyPEM(pub)
		if err != nil {
			return nil, err
		}
		return json.Marshal(struct {
			SignatureKeys []string `json:"signature_keys"`
		}{[]string{pemKey}})
	}
	if err != nil {
		return nil, err
	}
	var wk struct {
		Keys []string `json:"signature_keys"`
	}
	if err := json.Unmarshal(data, &wk); err != nil {
		return nil, fmt.Errorf("%s is not valid: %w", p, err)
	}
	for _, k := range wk.Keys {
		if listed, err := extfile.ParsePublicKey(k); err == nil && extfile.Fingerprint(listed) == fp {
			return nil, nil
		}
	}
	return nil, fmt.Errorf("%s does not list the key %s: one key signs a tree's extensions and its index", p, fp)
}

// scan reads the tree's extension files, in both layouts, and answers each name's builds with the
// directories (relative to the tree, with slashes, in order) each sits in. Every file is checked as
// kista checks a build it takes (its footer and the grammar of what it names), against its path, and
// for the key's signature. The index's own directory and .well-known are not read.
func scan(root string, pub *rsa.PublicKey, fp string, maxBody int64) (map[string]map[buildKey][]string, error) {
	names := map[string]map[buildKey][]string{}
	type placed struct {
		key  buildKey
		file string
	}
	at := map[[2]string]placed{} // (directory, name): one build
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "-" || rel == ".well-known" {
				return filepath.SkipDir
			}
			return nil
		}
		stem, gz := strings.CutSuffix(d.Name(), gzSuffix)
		name, ok := strings.CutSuffix(stem, extSuffix)
		if !ok {
			return nil
		}
		refuse := func(format string, a ...any) error { return fmt.Errorf("%s: %s", rel, fmt.Sprintf(format, a...)) }
		if !d.Type().IsRegular() {
			return refuse("it is not a regular file")
		}
		var version, duckdb, platform string
		switch segs := strings.Split(rel, "/"); {
		case len(segs) == 3:
			duckdb, platform = segs[0], segs[1]
		case len(segs) == 5 && segs[0] == name:
			version, duckdb, platform = segs[1], segs[2], segs[3]
		default:
			return refuse("it is in neither layout: <duckdb version>/<platform>/<name>%s or <name>/<version>/<duckdb version>/<platform>/<name>%s",
				extSuffix, extSuffix)
		}
		ext, done, err := open(p, gz, maxBody)
		if err != nil {
			return refuse("%v", err)
		}
		defer done()
		b, err := release.BuildFrom(ext, "", name, "")
		if err != nil {
			return refuse("%v", err)
		}
		if err := release.ValidDuckDBVersion(duckdb); err != nil {
			return refuse("%v", err)
		}
		if platform != b.Platform {
			return refuse("its footer names the platform %s", b.Platform)
		}
		if version != "" && version != b.PackageVersion {
			return refuse("its footer names the version %s", b.PackageVersion)
		}
		if _, ok := extfile.Verify(ext.Hash, ext.Signature, []*rsa.PublicKey{pub}); !ok {
			return refuse("its signature does not verify by the key %s (this command signs no extension)", fp)
		}
		k := buildKey{b.PackageVersion, b.Platform, b.BodyHash}
		dir := path.Dir(rel)
		if was, ok := at[[2]string{dir, name}]; ok {
			if was.key != k {
				return refuse("it is another build than %s beside it", was.file)
			}
			return nil // the plain file and its .gz
		}
		at[[2]string{dir, name}] = placed{k, d.Name()}
		if names[name] == nil {
			names[name] = map[buildKey][]string{}
		}
		names[name][k] = append(names[name][k], dir)
		return nil
	})
	return names, err
}

// open parses an extension file; a .gz one is inflated into a temporary file first (an extension's
// hash is read by offsets).
func open(p string, gz bool, maxBody int64) (*extfile.File, func(), error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, nil, err
	}
	done := func() { f.Close() }
	if gz {
		zr, err := gzip.NewReader(f)
		if err != nil {
			done()
			return nil, nil, fmt.Errorf("a malformed gzip file: %w", err)
		}
		tmp, err := os.CreateTemp("", "kista-repo-index-*")
		if err != nil {
			done()
			return nil, nil, err
		}
		gzFile := f
		f, done = tmp, func() { tmp.Close(); _ = os.Remove(tmp.Name()) }
		n, err := io.Copy(tmp, io.LimitReader(zr, maxBody+1))
		gzFile.Close()
		if err != nil {
			done()
			return nil, nil, fmt.Errorf("a malformed gzip file: %w", err)
		}
		if n > maxBody {
			done()
			return nil, nil, extfile.ErrTooLarge
		}
	}
	fi, err := f.Stat()
	if err != nil {
		done()
		return nil, nil, err
	}
	ext, err := extfile.Open(f, fi.Size(), maxBody)
	if err != nil {
		done()
		return nil, nil, err
	}
	return ext, done, nil
}

// readBounded reads a regular file of at most max bytes.
func readBounded(p string, max int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", p, max)
	}
	return data, nil
}

// writeFile writes a file of the tree through a temporary one beside it, so a web server reading
// the tree never sees half a file.
func writeFile(root, rel string, data []byte) error {
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".kista-repo-index-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// entryMeta is a name's checked metadata: the text as a part carries it, and the icon's bytes.
type entryMeta struct {
	text info.Meta
	icon []byte
}

// metaEntry is a name's row of the -meta file. The format is part of the compatibility promise.
type metaEntry struct {
	Summary    string `yaml:"summary"`
	Docs       string `yaml:"docs"`
	Homepage   string `yaml:"homepage"`
	Repository string `yaml:"repository"`
	License    string `yaml:"license"`
	Icon       string `yaml:"icon"`
}

// readMeta reads the -meta file: YAML keyed by name. Every value passes the checks an
// administrator's write passes on a server (spec 0036, spec 0050) and is kept as that write would
// store it. An icon is a path to a PNG, relative to the -meta file's directory.
func readMeta(ctx context.Context, p string, l release.MetaLimits) (map[string]entryMeta, error) {
	if p == "" {
		return nil, nil
	}
	var rows map[string]metaEntry
	if err := decodeYAML(p, &rows); err != nil {
		return nil, err
	}
	out := make(map[string]entryMeta, len(rows))
	for name, r := range rows {
		bad := func(err error) (map[string]entryMeta, error) { return nil, fmt.Errorf("%s: %s: %w", p, name, err) }
		var m entryMeta
		var err error
		if m.text.Summary, err = release.CheckSummary(r.Summary, l.SummaryMax); err != nil {
			return bad(err)
		}
		if m.text.License, err = release.CheckLicense(r.License, l.LicenseMax); err != nil {
			return bad(err)
		}
		for _, u := range []struct {
			member string
			in     string
			out    *string
		}{{"docs", r.Docs, &m.text.Docs}, {"homepage", r.Homepage, &m.text.Homepage}, {"repository", r.Repository, &m.text.Repository}} {
			if *u.out, err = release.CheckURL(u.member, u.in, l.URLMax); err != nil {
				return bad(err)
			}
		}
		if r.Icon != "" {
			ip := r.Icon
			if !filepath.IsAbs(ip) {
				ip = filepath.Join(filepath.Dir(p), ip)
			}
			if m.icon, err = readBounded(ip, l.Icon.MaxBytes); err != nil {
				return bad(fmt.Errorf("icon: %w", err))
			}
			if _, err := icon.Check(ctx, m.icon, l.Icon); err != nil {
				return bad(fmt.Errorf("icon %s: %w", ip, err))
			}
		}
		out[name] = m
	}
	return out, nil
}

// revokedRow is a row of the -revoked file: a part's revoked row and its name. The format is part
// of the compatibility promise.
type revokedRow struct {
	Name     string `yaml:"name"`
	Version  string `yaml:"version"`
	Platform string `yaml:"platform"`
	BodyHash string `yaml:"body_hash"`
	State    string `yaml:"state"`
	Reason   string `yaml:"reason"`
}

var bodyHashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// readRevoked reads the -revoked file: a YAML list of the builds the repository took back, each
// once, in one of spec 0039's states. It answers each name's rows in a part's order.
func readRevoked(p string) (map[string][]info.Revoked, error) {
	if p == "" {
		return nil, nil
	}
	var rows []revokedRow
	if err := decodeYAML(p, &rows); err != nil {
		return nil, err
	}
	out := map[string][]info.Revoked{}
	seen := map[[4]string]bool{}
	for i, r := range rows {
		bad := func(format string, a ...any) (map[string][]info.Revoked, error) {
			return nil, fmt.Errorf("%s: row %d: %s", p, i+1, fmt.Sprintf(format, a...))
		}
		if err := release.ValidName(r.Name); err != nil {
			return bad("%v", err)
		}
		if err := release.ValidExtVersion(r.Version); err != nil {
			return bad("%v", err)
		}
		if err := release.ValidPlatform(r.Platform); err != nil {
			return bad("%v", err)
		}
		if !bodyHashRE.MatchString(r.BodyHash) {
			return bad("body_hash is 64 lowercase hex characters, as kista ext inspect prints it")
		}
		if store.RevocationRank(r.State) == 0 {
			return bad("state is %s, %s or %s", store.RevokeWithdrawn, store.RevokeBlocked, store.RevokeYanked)
		}
		if r.Reason != store.CleanReason(r.Reason) {
			return bad("reason is printable text of at most %d bytes", store.MaxRevocationReason)
		}
		k := [4]string{r.Name, r.Version, r.Platform, r.BodyHash}
		if seen[k] {
			return bad("%s %s %s (%s) is listed twice", r.Name, r.Version, r.Platform, r.BodyHash)
		}
		seen[k] = true
		out[r.Name] = append(out[r.Name], info.Revoked{Version: r.Version, Platform: r.Platform, BodyHash: r.BodyHash,
			State: r.State, Reason: r.Reason})
	}
	for _, list := range out {
		slices.SortFunc(list, func(a, b info.Revoked) int {
			return buildKey{a.Version, a.Platform, a.BodyHash}.compare(buildKey{b.Version, b.Platform, b.BodyHash})
		})
	}
	return out, nil
}

// errYAML is a -meta or -revoked file that is not in its format.
var errYAML = errors.New("not in the file's format")

// decodeYAML reads one of the command's YAML files into its fixed type, strictly: one document, no
// unknown key, no key twice, no anchor, alias or merge key.
func decodeYAML(p string, into any) error {
	data, err := readBounded(p, maxInput)
	if err != nil {
		return err
	}
	bad := func(err error) error { return fmt.Errorf("%s: %w: %v", p, errYAML, err) }
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return bad(err)
	}
	if err := plainYAML(&doc); err != nil {
		return bad(err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(into); err != nil && !errors.Is(err, io.EOF) { // an empty file lists nothing
		return bad(err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return bad(errors.New("the file is one YAML document"))
	}
	return nil
}

// plainYAML refuses what a fixed format has no use for and a reader could be made to expand.
func plainYAML(n *yaml.Node) error {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return fmt.Errorf("line %d: anchors and aliases are not read", n.Line)
	}
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 && c.Tag == "!!merge" {
			return fmt.Errorf("line %d: merge keys are not read", c.Line)
		}
		if err := plainYAML(c); err != nil {
			return err
		}
	}
	return nil
}
