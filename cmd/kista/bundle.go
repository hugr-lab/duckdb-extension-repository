package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hugr-lab/duckdb-extension-repository/internal/bundle"
	"github.com/hugr-lab/duckdb-extension-repository/internal/extfile"
	"github.com/hugr-lab/duckdb-extension-repository/internal/license"
	"github.com/hugr-lab/duckdb-extension-repository/internal/store"
	"github.com/hugr-lab/duckdb-extension-repository/internal/upstream/duckdbkeys"
)

const bundleUsage = `usage: kista bundle keygen -o <key.pem>                         a bundle key; prints its fingerprint
       kista bundle keys <prefix>                              a repository's listed key fingerprints
       kista bundle sign -key <key.pem> -plan <plan.json> -in <unsigned> -o <out>   sign an exported bundle offline
       kista bundle inspect <bundle> [-plan <plan.json>]       check a bundle's consistency offline`

// bundleCmd is spec 0014's client side: no server configuration, no database.
func bundleCmd(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, bundleUsage)
		return 2
	}
	var err error
	switch args[0] {
	case "keygen":
		err = bundleKeygen(args[1:], stdout)
	case "keys":
		err = bundleKeys(args[1:], stdout)
	case "sign":
		err = bundleSign(args[1:], stdout)
	case "inspect":
		var ok bool
		if ok, err = bundleInspect(args[1:], stdout); err == nil && !ok {
			return 1
		}
	default:
		fmt.Fprintln(stderr, bundleUsage)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "kista bundle %s: %v\n", args[0], err)
		return 1
	}
	return 0
}

func bundleKeygen(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	out := fs.String("o", "", "the private key file to write (mode 0600)")
	if err := fs.Parse(args); err != nil || *out == "" || fs.NArg() != 0 {
		return errors.New("usage: kista bundle keygen -o <key.pem>")
	}
	pemBytes, fp, err := bundle.GenerateKey()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(pemBytes); err != nil {
		f.Close()
		_ = os.Remove(*out)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(*out)
		return err
	}
	fmt.Fprintln(stdout, fp)
	return nil
}

// bundleKeys prints the fingerprints a repository's .well-known file lists, to compare with what
// its publisher published out of band before pinning them.
func bundleKeys(args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: kista bundle keys <https://host/tenant/channel>")
	}
	prefix := strings.TrimRight(args[0], "/")
	if err := bundle.ValidPrefix(prefix); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, prefix+"/.well-known/duckdb-extension-repo.json", nil)
	if err != nil {
		return err
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %s", req.URL, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, bundle.MaxWellKnown+1))
	if err != nil {
		return err
	}
	keys, err := wellKnownKeys(data)
	if err != nil {
		return err
	}
	for _, k := range keys {
		fmt.Fprintln(stdout, extfile.Fingerprint(k))
	}
	return nil
}

// wellKnownKeys parses a .well-known file's signature_keys, at most 64 KiB.
func wellKnownKeys(data []byte) ([]*rsa.PublicKey, error) {
	if len(data) > bundle.MaxWellKnown {
		return nil, fmt.Errorf("the .well-known file is over %d bytes", bundle.MaxWellKnown)
	}
	var wk struct {
		Keys []string `json:"signature_keys"`
	}
	if err := json.Unmarshal(data, &wk); err != nil {
		return nil, fmt.Errorf("the .well-known file is not valid: %w", err)
	}
	var out []*rsa.PublicKey
	for _, k := range wk.Keys {
		if pub, err := extfile.ParsePublicKey(k); err == nil {
			out = append(out, pub)
		}
	}
	return extfile.DedupKeys(out), nil
}

// bundleSign signs an unsigned bundle: it copies it once, inserting the signature and the key
// after the manifest.
func bundleSign(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	keyFile := fs.String("key", "", "the bundle key (PKCS#8 PEM)")
	planFile := fs.String("plan", "", "the plan the bundle answers: its bundle keys must list this key")
	in := fs.String("in", "", "the unsigned bundle")
	out := fs.String("o", "", "the signed bundle to write")
	if err := fs.Parse(args); err != nil || *keyFile == "" || *planFile == "" || *in == "" || *out == "" || fs.NArg() != 0 {
		return errors.New("usage: kista bundle sign -key <key.pem> -plan <plan.json> -in <unsigned> -o <out>")
	}
	planData, err := os.ReadFile(*planFile)
	if err != nil {
		return err
	}
	var plan bundle.Plan
	if err := bundle.Decode(planData, &plan); err != nil {
		return err
	}
	if err := plan.Validate(); err != nil {
		return err
	}
	kb, err := os.ReadFile(*keyFile)
	if err != nil {
		return err
	}
	priv, err := bundle.ParsePrivateKey(kb)
	if err != nil {
		return err
	}
	fp := bundle.Fingerprint(priv.Public().(ed25519.PublicKey))
	if !slices.Contains(plan.BundleKeys, fp) {
		return fmt.Errorf("the key %s is not among the plan's bundle keys", fp)
	}
	src, err := os.Open(*in)
	if err != nil {
		return err
	}
	defer src.Close()
	b, err := bundle.Open(src, time.Time{}, nil)
	if err != nil {
		return err
	}
	if b.Signed {
		return errors.New("the bundle is already signed")
	}
	m := b.Manifest
	if m.Plan.SHA256 != sha(planData) {
		return errors.New("the bundle answers another plan")
	}
	if err := withinPlan(m, &plan); err != nil {
		return err
	}
	if _, newer := licenceProblems(m); len(newer) > 0 { // spec 0046: skipped by themselves, the bundle is signed
		for _, n := range newer {
			fmt.Fprintln(stdout, n)
		}
	}
	if _, err := os.Stat(*out); err == nil {
		return fmt.Errorf("%s exists", *out)
	}
	cells := map[string]bundle.Cell{}
	for _, s := range m.Sources {
		for _, c := range s.Cells {
			if c.Outcome == bundle.Fetched {
				cells[c.File] = c
			}
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(*out), ".kista-bundle-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	defer tmp.Close()
	w := bundle.NewWriter(tmp)
	if err := bundle.WriteHead(w, b.ManifestBytes, priv); err != nil {
		return err
	}
	wellKnown, files := 0, 0
	for {
		it, err := b.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if s := it.WellKnown; s != nil {
			if err := w.Entry(s.WellKnown.Path, int64(len(it.Data)), strings.NewReader(string(it.Data))); err != nil {
				return err
			}
			wellKnown++
			continue
		}
		// copy the file while checking it inflates to what the manifest says: a signature vouches
		// for the bundle's contents, not only its manifest
		c := cells[it.File]
		pr, pw := io.Pipe()
		checked := make(chan error, 1)
		go func() {
			n, h, err := bundle.Inflate(pr, c.InflatedSize, io.Discard)
			if err == nil && (n != c.InflatedSize || h != c.SHA256) {
				err = errors.New("the inflated file's size or hash differs from the manifest's")
			}
			pr.CloseWithError(err)
			checked <- err
		}()
		err = w.Entry(it.File, it.Size, io.TeeReader(it.R, pw))
		pw.CloseWithError(err)
		if cerr := <-checked; cerr != nil {
			return fmt.Errorf("%s: %w", it.File, cerr)
		}
		if err != nil {
			return err
		}
		files++
	}
	wantWK := 0
	for _, s := range m.Sources {
		if s.WellKnown != nil {
			wantWK++
		}
	}
	if !b.Ended() || files != len(cells) || wellKnown != wantWK {
		return fmt.Errorf("the bundle is incomplete: %d of %d files, %d of %d .well-known files", files, len(cells), wellKnown, wantWK)
	}
	if err := w.Close(); err != nil {
		return err
	}
	// the owner's only, as the export writes it: a bundle may carry licences (spec 0021)
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), *out); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "signed with %s\nsha256 %s\n", fp, w.SHA256())
	return nil
}

// withinPlan refuses a manifest with a source or a cell its plan did not ask for.
func withinPlan(m *bundle.Manifest, p *bundle.Plan) error {
	if m.Plan.Licenses != p.Licenses || m.Plan.LicenseHolder != p.LicenseHolder {
		return errors.New("the bundle's licence request differs from the plan's")
	}
	if ps, _ := licenceProblems(m); len(ps) > 0 {
		return errors.New(ps[0])
	}
	asked := map[string]map[[3]string]bool{}
	for _, s := range p.Sources {
		cs := map[[3]string]bool{}
		for _, c := range s.Cells {
			cs[[3]string{c.DuckDBVersion, c.Platform, c.Name}] = true
		}
		asked[s.Kind+"\x00"+s.Prefix] = cs
	}
	for _, s := range m.Sources {
		cs, ok := asked[s.Kind+"\x00"+s.Prefix]
		if !ok {
			return fmt.Errorf("the plan asks for no source %s %s", s.Kind, s.Prefix)
		}
		for _, c := range s.Cells {
			if !cs[[3]string{c.DuckDBVersion, c.Platform, c.Name}] {
				return fmt.Errorf("the plan asks for no cell %s %s %s of %s %s", c.DuckDBVersion, c.Platform, c.Name, s.Kind, s.Prefix)
			}
		}
	}
	return nil
}

// licenceProblems lists the licences a manifest carries that are not what they are carried as: a
// token that does not parse, of another extension, or of another holder than the plan named. The
// site checks them again, with their signatures.
// licenceProblems checks the licences a bundle carries: each one's extension and holder. One in a
// format newer than this kista reads (spec 0046) is no problem of the bundle's: it is skipped by
// itself and named in newer; the import refuses it by itself too.
func licenceProblems(m *bundle.Manifest) (out, newer []string) {
	for _, s := range m.Sources {
		for _, l := range s.Licenses {
			t, err := license.Parse(l.Token)
			_, later := license.Newer(l.Token)
			switch {
			case err != nil && later:
				newer = append(newer, fmt.Sprintf("%s: the licence of %s is in a format newer than this kista reads: not checked here", s.Prefix, l.Name))
			case err != nil:
				out = append(out, fmt.Sprintf("%s: the licence of %s: %v", s.Prefix, l.Name, err))
			case t.Extension != l.Name:
				out = append(out, fmt.Sprintf("%s: the licence carried for %s is of %s", s.Prefix, l.Name, t.Extension))
			case m.Plan.LicenseHolder != "" && t.HolderID != m.Plan.LicenseHolder:
				out = append(out, fmt.Sprintf("%s: the licence of %s is of holder %q, the plan expects %q", s.Prefix, l.Name, t.HolderID, m.Plan.LicenseHolder))
			}
		}
	}
	return out, newer
}

// defaultMaxBody is blob.max_body's default: inspect has no configuration to read it from.
const defaultMaxBody = 1 << 30

// bundleInspect checks a bundle offline: the manifest's signature with the bundle's own key, every
// entry's hash and size, every file's source signature, footer and spec 0008's checks. With -plan
// it adds the site's pins and filters: whether the bundle key is pinned, each source's keys pinned,
// listed only or missing, and the cells' version filters. Without -plan a bundle is reported
// consistent, not trusted.
func bundleInspect(args []string, stdout io.Writer) (bool, error) {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	planFile := fs.String("plan", "", "the site's plan, for its pins")
	maxBody := fs.Int64("max-body", defaultMaxBody, "the largest file to inflate (the site's blob.max_body), in bytes")
	var file string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return false, err
		}
		if args = fs.Args(); len(args) > 0 {
			if file != "" {
				return false, errors.New("one bundle at a time")
			}
			file, args = args[0], args[1:]
		}
	}
	if file == "" {
		return false, errors.New("usage: kista bundle inspect <bundle> [-plan <plan.json>] [-max-body <bytes>]")
	}
	var plan *bundle.Plan
	var planSHA string
	if *planFile != "" {
		data, err := os.ReadFile(*planFile)
		if err != nil {
			return false, err
		}
		plan = &bundle.Plan{}
		if err := bundle.Decode(data, plan); err != nil {
			return false, err
		}
		if err := plan.Validate(); err != nil {
			return false, err
		}
		planSHA = sha(data)
	}
	f, err := os.Open(file)
	if err != nil {
		return false, err
	}
	defer f.Close()
	b, err := bundle.Open(f, time.Now(), nil)
	if err != nil {
		return false, err
	}
	m := b.Manifest
	var problems []string
	problem := func(format string, args ...any) {
		if len(problems) < 50 {
			problems = append(problems, fmt.Sprintf(format, args...))
		}
	}
	switch {
	case !b.Signed:
		problem("unsigned: kista bundle sign signs it")
	case bundle.Verify(b.Pub, b.ManifestBytes, b.Sig) != nil:
		problem("the manifest's signature does not verify with the bundle's key")
	}
	by := m.Exporter.PublicURL
	if by == "" {
		by = "a kista without a public URL"
	}
	for_ := ""
	if m.Plan.Tenant != "" { // a plan's tenant informs only (spec 0053 phase 5b-6); kista writes none
		for_ = ", for tenant " + m.Plan.Tenant
	}
	fmt.Fprintf(stdout, "bundle %s, made %s by %s (%s)%s\n", m.ID, m.CreatedAt.Format(time.RFC3339),
		by, m.Exporter.Version, for_)
	if b.Signed {
		pinned := ""
		if plan != nil {
			ok := slices.Contains(plan.BundleKeys, b.Fingerprint)
			pinned = map[bool]string{true: " (pinned by the plan)", false: " (NOT pinned by the plan)"}[ok]
			if !ok {
				problem("the bundle key %s is not pinned by the plan", b.Fingerprint)
			}
		}
		fmt.Fprintf(stdout, "bundle key %s%s\n", b.Fingerprint, pinned)
	}
	if plan != nil && planSHA != m.Plan.SHA256 {
		problem("the bundle answers another plan (sha256 %s, made %s)", m.Plan.SHA256, m.Plan.CreatedAt.Format(time.RFC3339))
	}
	planKeys := map[string][]string{}
	planVersions := map[string]map[[3]string][]string{}
	if plan != nil {
		for _, s := range plan.Sources {
			k := s.Kind + "\x00" + s.Prefix
			planKeys[k] = s.Keys
			planVersions[k] = map[[3]string][]string{}
			for _, c := range s.Cells {
				planVersions[k][[3]string{c.DuckDBVersion, c.Platform, c.Name}] = c.Versions
			}
		}
	}
	for _, l := range m.LeftOut { // spec 0046
		problem("source %s %s is of package type %s, not known here: an import leaves it out (upgrade this kista)", l.Kind, l.Prefix, l.PackageType)
	}
	outcomes := map[string]int{}
	for _, s := range m.Sources {
		for _, c := range s.Cells {
			outcomes[c.Outcome]++
		}
		for _, l := range s.Licenses {
			if t, err := license.Parse(l.Token); err == nil {
				fmt.Fprintf(stdout, "source %s licence %s, holder %q %q, key %s, expires %s\n", s.Prefix, l.Name, t.HolderID,
					bundle.Text(t.Holder, 200), t.Key, time.Unix(t.ExpiresAt, 0).UTC().Format(time.RFC3339))
			}
		}
	}
	if m.Plan.Licenses {
		holder := "any holder"
		if m.Plan.LicenseHolder != "" {
			holder = fmt.Sprintf("holder %q", m.Plan.LicenseHolder)
		}
		fmt.Fprintf(stdout, "the plan asks for licences, of %s\n", holder)
	}
	if plan != nil && (m.Plan.Licenses != plan.Licenses || m.Plan.LicenseHolder != plan.LicenseHolder) {
		problem("the bundle's licence request differs from the plan's")
	}
	lps, newer := licenceProblems(m)
	for _, p := range lps {
		problem("%s", p)
	}
	for _, n := range newer {
		fmt.Fprintln(stdout, n)
	}
	// the keys each source's files verify with: DuckDB's, or the .well-known file's (the plan's
	// pins among them, with -plan)
	repoKeys := map[*bundle.Source][]*rsa.PublicKey{}
	opts := bundle.CheckOptions{FileChecks: true, Keys: func(s *bundle.Source) []*rsa.PublicKey {
		switch s.Kind {
		case store.UpstreamCore:
			return duckdbkeys.Core()
		case store.UpstreamCommunity:
			return duckdbkeys.Community()
		}
		return repoKeys[s]
	}}
	if plan != nil {
		opts.Versions = func(r bundle.Ref) []string {
			return planVersions[r.Source.Kind+"\x00"+r.Source.Prefix][[3]string{r.Cell.DuckDBVersion, r.Cell.Platform, r.Cell.Name}]
		}
	}
	byFile := m.CellsByFile()
	var files, size, inflated, largest int64
	for {
		it, err := b.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			problem("%v", err)
			break
		}
		if s := it.WellKnown; s != nil {
			ks, err := wellKnownKeys(it.Data)
			if err != nil {
				problem("%s: %v", s.Prefix, err)
				continue
			}
			k := s.Kind + "\x00" + s.Prefix
			var listed []string
			for _, key := range ks {
				fp := extfile.Fingerprint(key)
				listed = append(listed, fp)
				state := ""
				if plan != nil {
					state = map[bool]string{true: " pinned", false: " listed, not pinned"}[slices.Contains(planKeys[k], fp)]
				}
				fmt.Fprintf(stdout, "source %s key %s%s\n", s.Prefix, fp, state)
			}
			if plan != nil {
				for _, fp := range planKeys[k] {
					if !slices.Contains(listed, fp) {
						fmt.Fprintf(stdout, "source %s key %s pinned, not listed\n", s.Prefix, fp)
					}
				}
				ks = slices.DeleteFunc(ks, func(key *rsa.PublicKey) bool { return !slices.Contains(planKeys[k], extfile.Fingerprint(key)) })
			}
			repoKeys[s] = ks
			continue
		}
		refs := byFile[it.File]
		files++
		size += it.Size
		c0 := refs[0].Cell
		inflated += c0.InflatedSize
		largest = max(largest, c0.InflatedSize)
		if c0.InflatedSize > *maxBody+extfile.SignatureSize {
			problem("%s: %d bytes inflated, over -max-body", it.File, c0.InflatedSize)
			continue
		}
		for _, e := range inspectFile(it, refs, opts) {
			problem("%s: %v", it.File, e)
		}
	}
	if missing := b.Missing(); len(missing) > 0 && b.Ended() {
		problem("the manifest names entries the bundle lacks: %s", strings.Join(missing, ", "))
	}
	if !b.Ended() && len(problems) == 0 {
		problem("the bundle ends before its end of archive")
	}
	outs := make([]string, 0, len(outcomes))
	for o, n := range outcomes {
		outs = append(outs, fmt.Sprintf("%s %d", o, n))
	}
	slices.Sort(outs)
	fmt.Fprintf(stdout, "cells: %s\nfiles: %d, %d bytes, %d inflated\nthe import needs about %d bytes of spool\n",
		strings.Join(outs, ", "), files, size, inflated, largest)
	if b.Ended() {
		fmt.Fprintf(stdout, "sha256 %s\n", b.SHA256())
	}
	if b.Skipped() > 0 {
		fmt.Fprintf(stdout, "%d bytes of entries read through\n", b.Skipped())
	}
	for _, p := range problems {
		fmt.Fprintf(stdout, "problem: %s\n", p)
	}
	if len(problems) > 0 {
		return false, nil
	}
	if plan == nil {
		fmt.Fprintln(stdout, "consistent (not checked against a site's pins: give -plan)")
	} else {
		fmt.Fprintln(stdout, "consistent with the plan's pins")
	}
	return true, nil
}

// inspectFile inflates one file into a temporary file and checks it against every cell it fills.
func inspectFile(it bundle.Item, refs []bundle.Ref, opts bundle.CheckOptions) []error {
	c0 := refs[0].Cell
	tmp, err := os.CreateTemp("", "kista-inspect-*")
	if err != nil {
		return []error{err}
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	defer tmp.Close()
	n, h, err := bundle.Inflate(it.R, c0.InflatedSize, tmp)
	if err != nil {
		return []error{err}
	}
	if n != c0.InflatedSize || h != c0.SHA256 {
		return []error{errors.New("the inflated file's size or hash differs from the manifest's")}
	}
	ef, err := extfile.Open(tmp, n, n)
	if err != nil {
		return []error{err}
	}
	return bundle.CheckFile(ef, refs, opts)
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
