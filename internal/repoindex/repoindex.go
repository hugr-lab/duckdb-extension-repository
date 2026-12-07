// Package repoindex writes the index of a static repository (spec 0050, "A static repository"): a
// tree of signed extension files on a web server or an object store, with no kista behind it. From
// the tree alone it computes each build's info, each name's part and the signed root, in the
// formats of internal/info.
//
// It reads no database and no previous output, and it signs no extension: every extension file
// must already carry a signature of the one key that signs the root. Everything in the tree is
// read and written through an os.Root of the directory, and a link met anywhere in it refuses the
// run: the tree is what a web server will serve, and a link would have the index describe, or the
// run overwrite, a file that is not in it.
package repoindex

import (
	"cmp"
	"compress/gzip"
	"context"
	"crypto/rand"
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
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/icon"
	"github.com/hugr-lab/duckdb-extension-repository/internal/info"
	"github.com/hugr-lab/duckdb-extension-repository/internal/keys"
	"github.com/hugr-lab/duckdb-extension-repository/internal/pkgtype"
	"github.com/hugr-lab/duckdb-extension-repository/internal/regfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/release"
	"github.com/hugr-lab/duckdb-extension-repository/internal/signer"
	"github.com/hugr-lab/duckdb-extension-repository/internal/statement"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
)

const (
	// WellKnownPath is the file DuckDB reads a repository's keys from, relative to the tree.
	WellKnownPath = ".well-known/duckdb-extension-repo.json"

	extSuffix = ".duckdb_extension"
	// gzipSuffix follows extSuffix on a compressed extension file.
	gzipSuffix = ".gz"
	// tempPrefix begins the name of a file being written, beside the file it becomes.
	tempPrefix = ".kista-repo-index-"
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
	// .well-known file when this run wrote it, artifacts and infos, then parts, the root last. After
	// an error while writing, they are the files already replaced.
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

// plain words an error of kista's packages for the command line: without the package's own prefix.
func plain(err error) string {
	s := err.Error()
	for _, p := range []string{store.ErrInvalid.Error() + ": ", icon.ErrInvalid.Error() + ": ", "extfile: "} {
		s = strings.TrimPrefix(s, p)
	}
	return s
}

// Run indexes the tree. It checks everything before it writes anything: a refused tree is left as it
// was. An I/O error while writing may leave part of the output (Result.Files says what was
// replaced); the next run writes it whole.
func Run(ctx context.Context, o Options) (Result, error) {
	pub := o.Signer.Public()
	res := Result{Key: extfile.Fingerprint(pub)}
	dir, err := filepath.EvalSymlinks(o.Dir)
	if err != nil {
		return res, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return res, err
	}
	defer func() { _ = root.Close() }()

	found, err := walk(root)
	if err != nil {
		return res, err
	}
	wellKnown, err := checkWellKnown(root, pub, res.Key)
	if err != nil {
		return res, err
	}
	revoked, err := readRevoked(o.Revoked)
	if err != nil {
		return res, err
	}
	meta, metaNames, err := readMeta(ctx, o.Meta, o.Limits)
	if err != nil {
		return res, err
	}
	names, err := scan(root, found, pub, res.Key, o.MaxBody)
	if err != nil {
		return res, err
	}
	for _, name := range slices.Sorted(maps.Keys(revoked)) {
		for _, r := range revoked[name] {
			// a body taken back is served at no path, under whatever version its file claims
			for _, k := range slices.SortedFunc(maps.Keys(names[name]), buildKey.compare) {
				if k.body != r.BodyHash {
					continue
				}
				as := ""
				if k.version != r.Version || k.platform != r.Platform {
					as = fmt.Sprintf(" as %s %s", k.version, k.platform)
				}
				return res, fmt.Errorf("%s: %s %s %s (%s) is revoked and still in the tree%s, in %s: a build taken back is served at no path",
					o.Revoked, name, r.Version, r.Platform, r.BodyHash, as, names[name][k][0])
			}
		}
		if _, ok := names[name]; !ok {
			names[name] = nil // a name with nothing left but what was taken back still has a part
		}
	}
	for _, name := range metaNames {
		if _, ok := names[name]; !ok {
			return res, fmt.Errorf("%s: %s: the tree has no build of that name and -revoked no row", o.Meta, name)
		}
	}
	if len(names) == 0 {
		return res, fmt.Errorf("%s holds no extension file (<name>%s or <name>%s%s) in either layout", o.Dir, extSuffix, extSuffix, gzipSuffix)
	}

	var artifacts, infos, parts []file
	rootFile := info.Root{V: info.Major, PackageType: pkgtype.DuckDBExtension}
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
				return res, fmt.Errorf("%s %s %s: its info: %w", name, k.version, k.platform, err)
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
			return res, fmt.Errorf("%s: %w", rel, err)
		}
		parts = append(parts, file{rel, data})
		rootFile.Names = append(rootFile.Names, info.RootName{Name: name, SHA256: info.Sum(data)})
	}
	res.Names = len(rootFile.Names)

	byPath := func(a, b file) int { return cmp.Compare(a.rel, b.rel) }
	slices.SortFunc(artifacts, byPath)
	slices.SortFunc(infos, byPath)
	var out []file
	if wellKnown != nil {
		out = append(out, file{WellKnownPath, wellKnown})
	}
	out = append(append(append(out, artifacts...), infos...), parts...) // parts are in name order already
	rels := []string{info.RootPath}
	for _, f := range out {
		rels = append(rels, f.rel)
	}
	slices.Sort(rels)
	// the last check, before the key is asked for anything: a refused run makes no signature
	if err := preflight(root, rels); err != nil {
		return res, err
	}

	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	rootFile.IssuedAt = statement.Timestamp(now())
	payload, err := rootFile.Payload()
	if err != nil {
		return res, fmt.Errorf("%s: %w", info.RootPath, err)
	}
	signed, err := info.SignRoot(ctx, o.Signer, payload)
	if err != nil {
		return res, fmt.Errorf("%s: %w", info.RootPath, err)
	}

	res.Files, err = write(root, append(out, file{info.RootPath, signed}))
	return res, err
}

// compareHref orders the paths one build's info sits at, to choose the one its part names: a
// versioned path before a flat one (a flat path is the next version's tomorrow), then byte order.
func compareHref(a, b string) int {
	return cmp.Or(cmp.Compare(strings.Count(b, "/"), strings.Count(a, "/")), cmp.Compare(a, b))
}

// checkWellKnown checks the tree's .well-known file and answers the file to write when the tree has
// none. One key, one tree: a file that is there lists the key and no other. It is read exactly: the
// member signature_keys by that name alone (no member twice, none in another case), every entry a
// key DuckDB would take. Kista's other readers of the file are lenient on purpose (they read a
// remote repository's); this one decides what a tree may claim, so it is strict and stays here.
func checkWellKnown(root *os.Root, pub *rsa.PublicKey, fp string) ([]byte, error) {
	data, err := regfile.ReadIn(root, WellKnownPath, keys.MaxWellKnown)
	if absent(err) { // a file in .well-known's place is refused where the output is checked, by name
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
	bad := func(format string, a ...any) ([]byte, error) {
		return nil, fmt.Errorf("%s: %s", WellKnownPath, fmt.Sprintf(format, a...))
	}
	if err := statement.MemberNames(data); err != nil {
		return bad("it is not one JSON object of members in lowercase, each once: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return bad("it is not valid: %v", err)
	}
	var list []string
	if raw, ok := doc["signature_keys"]; !ok || json.Unmarshal(raw, &list) != nil {
		return bad("signature_keys is a list of keys")
	}
	listed := false
	for i, k := range list {
		other, err := extfile.ParsePublicKey(k)
		if err != nil {
			return bad("signature_keys[%d] is not a key DuckDB takes: %s", i, plain(err))
		}
		if got := extfile.Fingerprint(other); got != fp {
			return bad("it lists another key, %s: one key signs a tree's extensions and its index (%s)", got, fp)
		}
		listed = true
	}
	if !listed {
		return bad("it does not list the key %s: one key signs a tree's extensions and its index", fp)
	}
	return nil, nil
}

// walk reads the whole tree once and answers its extension files, relative to it, in order. A link
// anywhere refuses the tree, the index's own directories included; an extension file that is not a
// regular file does too. The top-level directories - and .well-known hold no extension.
func walk(root *os.Root) ([]string, error) {
	var found []string
	err := fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("a link in the tree is not followed: %s", rel)
		}
		top, _, _ := strings.Cut(rel, "/")
		if d.IsDir() || top == "-" || top == ".well-known" {
			return nil
		}
		if _, ok := extensionName(d.Name()); !ok {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s: it is not a regular file", rel)
		}
		found = append(found, rel)
		return nil
	})
	return found, err
}

// extensionName is the name an extension file's name gives it.
func extensionName(base string) (string, bool) {
	return strings.CutSuffix(strings.TrimSuffix(base, gzipSuffix), extSuffix)
}

// scan reads the tree's extension files, in both layouts, and answers each name's builds with the
// directories (relative to the tree, with slashes, in order) each sits in. Every file is checked as
// kista checks a build it takes (its footer and the grammar of what it names), against its path, and
// for the key's signature.
func scan(root *os.Root, found []string, pub *rsa.PublicKey, fp string, maxBody int64) (map[string]map[buildKey][]string, error) {
	names := map[string]map[buildKey][]string{}
	type placed struct {
		key  buildKey
		file string
	}
	at := map[[2]string]placed{} // (directory, name): one build
	for _, rel := range found {
		refuse := func(format string, a ...any) (map[string]map[buildKey][]string, error) {
			return nil, fmt.Errorf("%s: %s", rel, fmt.Sprintf(format, a...))
		}
		dir, base := path.Split(rel)
		dir = strings.TrimSuffix(dir, "/")
		name, _ := extensionName(base)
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
		b, signed, err := readBuild(root, rel, name, pub, maxBody)
		if err != nil {
			return refuse("%s", plain(err))
		}
		if err := release.ValidDuckDBVersion(duckdb); err != nil {
			return refuse("%s", plain(err))
		}
		if platform != b.Platform {
			return refuse("its footer names the platform %s", b.Platform)
		}
		if version != "" && version != b.PackageVersion {
			return refuse("its footer names the version %s", b.PackageVersion)
		}
		// a C API build is served under every DuckDB version that takes its C API; any other loads
		// under its own alone
		if b.ABI != store.ABICStruct && duckdb != b.DuckDBVersion {
			return refuse("its footer names DuckDB %s", b.DuckDBVersion)
		}
		if !signed {
			return refuse("its signature does not verify by the key %s (this command signs no extension)", fp)
		}
		if err := info.CheckInfoHref(dir+"/"+name+info.Suffix, name); err != nil {
			return refuse("its info would have no address: %v", err)
		}
		k := buildKey{b.PackageVersion, b.Platform, b.BodyHash}
		if was, ok := at[[2]string{dir, name}]; ok {
			if was.key != k {
				return refuse("it is another build than %s beside it", was.file)
			}
			continue // the plain file and its .gz
		}
		at[[2]string{dir, name}] = placed{k, base}
		if names[name] == nil {
			names[name] = map[buildKey][]string{}
		}
		names[name][k] = append(names[name][k], dir)
	}
	return names, nil
}

// readBuild parses an extension file as the build kista would take it for, and says whether the key
// signed it. A .gz file is inflated into a temporary file first (an extension's hash is read by
// offsets), in the system's temporary directory.
func readBuild(root *os.Root, rel, name string, pub *rsa.PublicKey, maxBody int64) (store.Build, bool, error) {
	f, err := root.Open(rel)
	if err != nil {
		return store.Build{}, false, err
	}
	defer f.Close()
	if strings.HasSuffix(rel, gzipSuffix) {
		zr, err := gzip.NewReader(f)
		if err != nil {
			return store.Build{}, false, fmt.Errorf("a malformed gzip file: %w", err)
		}
		tmp, err := os.CreateTemp("", "kista-repo-index-*")
		if err != nil {
			return store.Build{}, false, err
		}
		defer func() { tmp.Close(); _ = os.Remove(tmp.Name()) }()
		n, err := io.Copy(tmp, io.LimitReader(zr, maxBody+1))
		if err != nil {
			return store.Build{}, false, fmt.Errorf("a malformed gzip file: %w", err)
		}
		if n > maxBody {
			return store.Build{}, false, extfile.ErrTooLarge
		}
		f = tmp
	}
	fi, err := f.Stat()
	if err != nil {
		return store.Build{}, false, err
	}
	ext, err := extfile.Open(f, fi.Size(), maxBody)
	if err != nil {
		return store.Build{}, false, err
	}
	b, err := release.BuildFrom(ext, "", name, "")
	if err != nil {
		return store.Build{}, false, err
	}
	_, signed := extfile.Verify(ext.Hash, ext.Signature, []*rsa.PublicKey{pub})
	return b, signed, nil
}

// absent reports that a path names nothing: it is not there, or something above it is not a
// directory (and is refused by its own name where the output's places are checked).
func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// preflight checks that every file can be written where it goes: nothing but directories above it,
// and nothing but a regular file, or nothing, in its place. It is the last check: nothing was
// written yet, and nothing was signed.
func preflight(root *os.Root, rels []string) error {
	for _, rel := range rels {
		for dir := path.Dir(rel); dir != "."; dir = path.Dir(dir) {
			fi, err := root.Lstat(dir)
			if absent(err) {
				continue
			}
			if err != nil {
				return err
			}
			if !fi.IsDir() {
				return fmt.Errorf("%s cannot be written: %s is not a directory", rel, dir)
			}
		}
		fi, err := root.Lstat(rel)
		if err != nil && !absent(err) {
			return err
		}
		if err == nil && !fi.Mode().IsRegular() {
			return fmt.Errorf("%s cannot be written: something that is not a regular file is in its place", rel)
		}
	}
	return nil
}

// makeDirs makes a directory of the tree and those above it, and answers the ones it made, the
// deepest last.
func makeDirs(root *os.Root, dir string) ([]string, error) {
	var missing []string
	for d := dir; d != "."; d = path.Dir(d) {
		if _, err := root.Lstat(d); err == nil {
			break
		}
		missing = append(missing, d)
	}
	slices.Reverse(missing)
	for i, d := range missing {
		if err := root.Mkdir(d, 0o755); err != nil {
			return missing[:i], err
		}
	}
	return missing, nil
}

// rename puts a written file in its place (a test fails it).
var rename = (*os.Root).Rename

// write writes the files: each whole into a temporary file beside its place, flushed to disk, and
// only then, in upload order, each renamed into place, so a web server reading the tree never sees
// half a file, and a run that cannot write everything replaces nothing. It answers the files
// replaced, which after a failed rename are not all of them.
func write(root *os.Root, out []file) (replaced []string, err error) {
	temps := make([]string, 0, len(out))
	var made []string // directories this run made
	defer func() {
		for _, t := range temps[len(replaced):] {
			_ = root.Remove(t)
		}
		if len(replaced) == 0 { // nothing was put in them: a failed run leaves no new directory
			for _, d := range slices.Backward(made) {
				_ = root.Remove(d)
			}
		}
	}()
	seen := map[string]bool{}
	for _, f := range out {
		dir := path.Dir(f.rel)
		nothing := func(err error) ([]string, error) {
			return nil, fmt.Errorf("writing %s: %w (nothing of the tree was replaced)", f.rel, err)
		}
		if !seen[dir] {
			seen[dir] = true
			dirs, err := makeDirs(root, dir)
			made = append(made, dirs...)
			if err != nil {
				return nothing(err)
			}
			// what a killed run left here: only this command writes names of this prefix
			entries, err := fs.ReadDir(root.FS(), dir)
			if err != nil {
				return nothing(err)
			}
			for _, e := range entries {
				if e.Type().IsRegular() && strings.HasPrefix(e.Name(), tempPrefix) {
					if err := root.Remove(dir + "/" + e.Name()); err != nil {
						return nothing(err)
					}
				}
			}
		}
		tmp := dir + "/" + tempPrefix + rand.Text()
		w, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return nothing(err)
		}
		temps = append(temps, tmp)
		_, err = w.Write(f.data)
		if err == nil {
			err = w.Sync()
		}
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nothing(err)
		}
	}
	for i, f := range out {
		if err := rename(root, temps[i], f.rel); err != nil {
			if len(replaced) == 0 {
				return nil, fmt.Errorf("%w (nothing of the tree was replaced)", err)
			}
			return replaced, fmt.Errorf("%w (already replaced: %s; the rest was not: run again)", err, strings.Join(replaced, ", "))
		}
		replaced = append(replaced, f.rel)
	}
	return replaced, nil
}

// entryMeta is a name's checked metadata: the text as a part carries it, and the icon's bytes.
type entryMeta struct {
	text info.Meta
	icon []byte
}

// readMeta reads the -meta file: a mapping with the one key extensions, a mapping by name of
// summary, docs, homepage, repository, license and icon. The format is part of the compatibility
// promise. Every value passes the checks an administrator's write passes on a server (spec 0036,
// spec 0050) and is kept as that write would store it. An icon is a path to a PNG, absolute or
// relative to the -meta file's directory. It answers the names in the file's order too.
func readMeta(ctx context.Context, p string, l release.MetaLimits) (map[string]entryMeta, []string, error) {
	if p == "" {
		return nil, nil, nil
	}
	y, doc, err := loadYAML(p)
	if err != nil || doc == nil {
		return nil, nil, err
	}
	_, top, err := y.members(doc, "the file", "extensions")
	if err != nil {
		return nil, nil, err
	}
	names, rows, err := y.members(top["extensions"], "extensions")
	if err != nil {
		return nil, nil, err
	}
	out := make(map[string]entryMeta, len(rows))
	for _, name := range names {
		bad := func(format string, a ...any) (map[string]entryMeta, []string, error) {
			return nil, nil, fmt.Errorf("%s: %s: %s", p, name, fmt.Sprintf(format, a...))
		}
		_, row, err := y.members(rows[name], name, "summary", "docs", "homepage", "repository", "license", "icon")
		if err != nil {
			return nil, nil, err
		}
		var r struct{ summary, docs, homepage, repository, license, icon string }
		for _, f := range []struct {
			member string
			into   *string
		}{{"summary", &r.summary}, {"docs", &r.docs}, {"homepage", &r.homepage}, {"repository", &r.repository},
			{"license", &r.license}, {"icon", &r.icon}} {
			if n, ok := row[f.member]; ok {
				if *f.into, err = y.text(n, name+": "+f.member); err != nil {
					return nil, nil, err
				}
			}
		}
		var m entryMeta
		if m.text.Summary, err = release.CheckSummary(r.summary, l.SummaryMax); err != nil {
			return bad("%s", plain(err))
		}
		if m.text.License, err = release.CheckLicense(r.license, l.LicenseMax); err != nil {
			return bad("%s", plain(err))
		}
		for _, u := range []struct {
			member string
			in     string
			out    *string
		}{{"docs", r.docs, &m.text.Docs}, {"homepage", r.homepage, &m.text.Homepage}, {"repository", r.repository, &m.text.Repository}} {
			if *u.out, err = release.CheckURL(u.member, u.in, l.URLMax); err != nil {
				return bad("%s", plain(err))
			}
		}
		if r.icon != "" {
			ip := r.icon
			if !filepath.IsAbs(ip) {
				ip = filepath.Join(filepath.Dir(p), ip)
			}
			if m.icon, err = regfile.Read(ip, l.Icon.MaxBytes); err != nil {
				return bad("icon: %v", err)
			}
			if _, err := icon.Check(ctx, m.icon, l.Icon); err != nil {
				return bad("icon %s: %s", ip, plain(err))
			}
		}
		out[name] = m
	}
	return out, names, nil
}

// readRevoked reads the -revoked file: a mapping with the one key revoked, a list of the builds the
// repository took back (name, version, platform, body_hash, state, and a reason or none), each
// once, in one of spec 0039's states. The format is part of the compatibility promise. It answers
// each name's rows in a part's order.
func readRevoked(p string) (map[string][]info.Revoked, error) {
	if p == "" {
		return nil, nil
	}
	y, doc, err := loadYAML(p)
	if err != nil || doc == nil {
		return nil, err
	}
	_, top, err := y.members(doc, "the file", "revoked")
	if err != nil {
		return nil, err
	}
	rows, err := y.list(top["revoked"], "revoked")
	if err != nil {
		return nil, err
	}
	out := map[string][]info.Revoked{}
	seen := map[[4]string]bool{}
	for i, n := range rows {
		what := fmt.Sprintf("row %d", i+1)
		bad := func(format string, a ...any) (map[string][]info.Revoked, error) {
			return nil, fmt.Errorf("%s: %s: %s", p, what, fmt.Sprintf(format, a...))
		}
		_, row, err := y.members(n, what, "name", "version", "platform", "body_hash", "state", "reason")
		if err != nil {
			return nil, err
		}
		var name, state string
		var r info.Revoked
		for _, m := range []struct {
			member   string
			into     *string
			required bool
		}{{"name", &name, true}, {"version", &r.Version, true}, {"platform", &r.Platform, true}, {"body_hash", &r.BodyHash, true},
			{"state", &state, true}, {"reason", &r.Reason, false}} {
			v, ok := row[m.member]
			if !ok {
				if m.required {
					return bad("%s is required", m.member)
				}
				continue
			}
			if *m.into, err = y.text(v, what+": "+m.member); err != nil {
				return nil, err
			}
		}
		if err := release.ValidName(name); err != nil {
			return bad("%s", plain(err))
		}
		if err := release.ValidExtVersion(r.Version); err != nil {
			return bad("%s", plain(err))
		}
		if err := release.ValidPlatform(r.Platform); err != nil {
			return bad("%s", plain(err))
		}
		if err := release.ValidBodyHash(r.BodyHash); err != nil {
			return bad("body_hash: %s, as kista ext inspect prints it", plain(err))
		}
		if store.RevocationRank(state) == 0 {
			return bad("state is %s, %s or %s", store.RevokeWithdrawn, store.RevokeBlocked, store.RevokeYanked)
		}
		if strings.ContainsAny(r.Reason, "\r\n") {
			return bad("reason is on one line (a block scalar written with | or > keeps a line break at its end: quote the text instead)")
		}
		if r.Reason != store.CleanReason(r.Reason) {
			return bad("reason is printable text of at most %d bytes", store.MaxRevocationReason)
		}
		k := [4]string{name, r.Version, r.Platform, r.BodyHash}
		if seen[k] {
			return bad("%s %s %s (%s) is listed twice", name, r.Version, r.Platform, r.BodyHash)
		}
		seen[k] = true
		r.State = state
		out[name] = append(out[name], r)
	}
	for _, list := range out {
		slices.SortFunc(list, func(a, b info.Revoked) int {
			return buildKey{a.Version, a.Platform, a.BodyHash}.compare(buildKey{b.Version, b.Platform, b.BodyHash})
		})
	}
	return out, nil
}
