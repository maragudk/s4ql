// Package vendortool implements vendoring and verification for official SQLite archives.
package vendortool

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"crypto/sha3"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Target configuration for a SQLite archive and its vendored output files.
type Target struct {
	// Dir is the directory holding the vendored files, relative to the repository root.
	Dir string
	// ManifestPath is the path to the JSON manifest file recording the vendored source.
	ManifestPath string
	// HeaderPath, when non-empty, is the path to a generated C header recording file checksums.
	HeaderPath string
	// GeneratedBy names the tool written into the generated C header comment.
	GeneratedBy string
	// Files are the file names extracted from the archive and written into Dir.
	Files []string
	// ArchivePrefix is the archive name prefix before "-<versionNumber>.zip", such as
	// "sqlite-amalgamation" or "sqlite-wasm".
	ArchivePrefix string
	// InnerDir is an optional subdirectory inside the archive root before the vendored files,
	// such as "jswasm/".
	InnerDir string
	// ArchiveDescription names the artifact kind in URL errors, such as "the amalgamation" or
	// "the WebAssembly build".
	ArchiveDescription string
	// URLFlagUsage is the help text for the -url flag.
	URLFlagUsage string
	// BuildSuffix, when non-empty, qualifies the build in status messages, such as
	// "WebAssembly build".
	BuildSuffix string
}

// Runner for a [Target]. Zero fields default to sqlite.org, a 5-minute HTTP client, and standard
// output and error.
type Runner struct {
	Target       Target
	BaseURL      string
	DownloadPage string
	Client       *http.Client
	Stdout       io.Writer
	Stderr       io.Writer
}

type manifest struct {
	Version string            `json:"version"`
	URL     string            `json:"url"`
	Size    int               `json:"size"`
	SHA3256 string            `json:"sha3_256"`
	SHA256  string            `json:"sha256"`
	Files   map[string]string `json:"files_sha256"`
}

type product struct {
	path string
	size int
	sha3 string
}

// Main entry point for a vendoring command for target.
func Main(target Target) {
	if err := (Runner{Target: target}).Run(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// Run the vendoring or verification command with args.
func (r Runner) Run(args []string) error {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(r.stderr())
	urlUsage := r.Target.URLFlagUsage
	if urlUsage == "" {
		urlUsage = "download URL of the zip, if not on the download page"
	}
	version := fs.String("version", "", "SQLite version to vendor, such as 3.54.1")
	url := fs.String("url", "", urlUsage)
	sum := fs.String("sha3", "", "SHA3-256 checksum of the zip, required with -url")
	verify := fs.Bool("verify", false, "verify the vendored files against the recorded source")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if _, err := os.Stat(r.Target.Dir); err != nil {
		return fmt.Errorf("run from the repository root: %w", err)
	}

	if *verify {
		if *version != "" || *url != "" || *sum != "" {
			return errors.New("-verify takes no other flags")
		}
		return r.verifyVendored()
	}

	if *version == "" {
		return errors.New("give -version or -verify")
	}

	if (*url == "") != (*sum == "") {
		return errors.New("give both -url and -sha3, or neither")
	}

	size := -1
	if *url == "" {
		if _, err := versionNumber(*version); err != nil {
			return err
		}
		page, err := get(r.Client, r.downloadPage())
		if err != nil {
			return err
		}
		p, err := r.Target.findProduct(page, *version, r.downloadPage())
		if err != nil {
			return err
		}
		*url, size, *sum = r.baseURL()+strings.TrimPrefix(p.path, "/"), p.size, p.sha3
	}
	if err := r.Target.checkURL(*url, *version, r.baseURL()); err != nil {
		return err
	}

	archive, err := get(r.Client, *url)
	if err != nil {
		return err
	}
	if err := checkArchive(archive, size, strings.ToLower(*sum), ""); err != nil {
		return err
	}

	contents, err := r.Target.extract(archive, *version)
	if err != nil {
		return err
	}

	m := manifest{
		Version: *version,
		URL:     *url,
		Size:    len(archive),
		SHA3256: sha3Hex(archive),
		SHA256:  sha256Hex(archive),
		Files:   map[string]string{},
	}
	for _, name := range r.Target.Files {
		m.Files[name] = sha256Hex(contents[name])
	}

	b, err := json.Marshal(m, jsontext.WithIndent("\t"), json.Deterministic(true))
	if err != nil {
		return err
	}

	outputs := map[string][]byte{r.Target.ManifestPath: append(b, '\n')}
	if r.Target.HeaderPath != "" {
		outputs[r.Target.HeaderPath] = r.Target.header(m)
	}
	for _, name := range r.Target.Files {
		outputs[filepath.Join(r.Target.Dir, name)] = contents[name]
	}
	if err := writeAll(outputs); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(r.stdout(), "Vendored %v from %v\n", r.Target.subject(*version), *url)
	return nil
}

func (r Runner) verifyVendored() error {
	b, err := os.ReadFile(r.Target.ManifestPath)
	if err != nil {
		return err
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	if err := r.Target.checkURL(m.URL, m.Version, r.baseURL()); err != nil {
		return err
	}

	page, err := get(r.Client, r.downloadPage())
	if err != nil {
		return err
	}
	if p, err := r.Target.findProduct(page, m.Version, r.downloadPage()); err == nil {
		if want := r.baseURL() + strings.TrimPrefix(p.path, "/"); m.URL != want || m.Size != p.size || m.SHA3256 != p.sha3 {
			return fmt.Errorf("recorded source differs from the download page: %v, %v bytes, SHA3-256 %v", want, p.size, p.sha3)
		}
	} else {
		_, _ = fmt.Fprintf(r.stdout(), "SQLite %v is no longer on the download page, so only the recorded checksums are checked\n", m.Version)
	}

	archive, err := get(r.Client, m.URL)
	if err != nil {
		return err
	}
	if err := checkArchive(archive, m.Size, m.SHA3256, m.SHA256); err != nil {
		return err
	}

	local := map[string][]byte{}
	for _, name := range r.Target.Files {
		if local[name], err = os.ReadFile(filepath.Join(r.Target.Dir, name)); err != nil {
			return err
		}
	}
	var h []byte
	if r.Target.HeaderPath != "" {
		if h, err = os.ReadFile(r.Target.HeaderPath); err != nil {
			return err
		}
	}
	if err := r.Target.checkVendored(m, archive, local, h); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(r.stdout(), "Verified %v against %v\n", r.Target.subject(m.Version), m.URL)
	return nil
}

func (r Runner) baseURL() string {
	if r.BaseURL != "" {
		return strings.TrimSuffix(r.BaseURL, "/") + "/"
	}
	return "https://sqlite.org/"
}

func (r Runner) downloadPage() string {
	if r.DownloadPage != "" {
		return r.DownloadPage
	}
	return "https://sqlite.org/download.html"
}

func (r Runner) stdout() io.Writer {
	if r.Stdout != nil {
		return r.Stdout
	}
	return os.Stdout
}

func (r Runner) stderr() io.Writer {
	if r.Stderr != nil {
		return r.Stderr
	}
	return os.Stderr
}

func (t Target) archiveName(version string) (string, error) {
	number, err := versionNumber(version)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%v-%v.zip", t.ArchivePrefix, number), nil
}

func (t Target) innerPrefix(version string) (string, error) {
	number, err := versionNumber(version)
	if err != nil {
		return "", err
	}
	prefix := fmt.Sprintf("%v-%v/", t.ArchivePrefix, number)
	if t.InnerDir != "" {
		prefix += strings.Trim(t.InnerDir, "/") + "/"
	}
	return prefix, nil
}

func (t Target) archiveDescription() string {
	if t.ArchiveDescription != "" {
		return t.ArchiveDescription
	}
	return "the archive"
}

func (t Target) generatedBy() string {
	if t.GeneratedBy != "" {
		return t.GeneratedBy
	}
	return "vendortool"
}

func (t Target) subject(version string) string {
	if t.BuildSuffix == "" {
		return "SQLite " + version
	}
	return "the SQLite " + version + " " + t.BuildSuffix
}

func (t Target) checkURL(rawURL, version, baseURL string) error {
	name, err := t.archiveName(version)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(rawURL, baseURL) || path.Base(rawURL) != name {
		return fmt.Errorf("%v is not %v of SQLite %v on %v", rawURL, t.archiveDescription(), version, baseURL)
	}
	return nil
}

func checkArchive(archive []byte, size int, sha3Sum, sha256Sum string) error {
	if size >= 0 && len(archive) != size {
		return fmt.Errorf("archive size is %v, want %v", len(archive), size)
	}
	if got := sha3Hex(archive); got != sha3Sum {
		return fmt.Errorf("archive SHA3-256 is %v, want %v", got, sha3Sum)
	}
	if got := sha256Hex(archive); sha256Sum != "" && got != sha256Sum {
		return fmt.Errorf("archive SHA-256 is %v, want %v", got, sha256Sum)
	}
	return nil
}

func (t Target) checkVendored(m manifest, archive []byte, local map[string][]byte, h []byte) error {
	contents, err := t.extract(archive, m.Version)
	if err != nil {
		return err
	}
	if len(m.Files) != len(t.Files) {
		return fmt.Errorf("manifest records %v files, want %v", len(m.Files), len(t.Files))
	}
	for _, name := range t.Files {
		b, ok := local[name]
		if !ok {
			return fmt.Errorf("missing %v", name)
		}
		if !bytes.Equal(b, contents[name]) {
			return fmt.Errorf("%v differs from the archive", name)
		}
		if got := sha256Hex(b); got != m.Files[name] {
			return fmt.Errorf("SHA-256 of %v is %v, recorded %v", name, got, m.Files[name])
		}
	}
	if t.HeaderPath != "" && !bytes.Equal(h, t.header(m)) {
		return fmt.Errorf("%v does not match the manifest; run the update again", filepath.Base(t.HeaderPath))
	}
	return nil
}

func (t Target) header(m manifest) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, `/*
** Code generated by %v. DO NOT EDIT.
**
** The version and the SHA-256 of each vendored file in %v/. The go command rebuilds a package when a
** file in its own directory changes, but not when a file in a subdirectory changes, so this header
** makes a change to the vendored files rebuild the binding.
*/
`, t.generatedBy(), filepath.Base(t.Dir))
	fmt.Fprintf(&b, "#define S4QL_SQLITE_VERSION %q\n", m.Version)
	for _, name := range t.Files {
		fmt.Fprintf(&b, "#define S4QL_SHA256_%v %q\n", strings.ToUpper(strings.ReplaceAll(name, ".", "_")), m.Files[name])
	}
	return b.Bytes()
}

func writeAll(outputs map[string][]byte) (err error) {
	names := slices.Sorted(maps.Keys(outputs))
	var temps []string
	defer func() {
		if err != nil {
			for _, tmp := range temps {
				_ = os.Remove(tmp)
			}
		}
	}()
	for _, name := range names {
		tmp := name + ".tmp"
		if writeErr := os.WriteFile(tmp, outputs[name], 0o644); writeErr != nil {
			return writeErr
		}
		temps = append(temps, tmp)
	}
	for _, name := range names {
		if renameErr := os.Rename(name+".tmp", name); renameErr != nil {
			return renameErr
		}
	}
	return nil
}

func (t Target) findProduct(page []byte, version, downloadPage string) (product, error) {
	name, err := t.archiveName(version)
	if err != nil {
		return product{}, err
	}
	productLine := regexp.MustCompile(`(?m)^PRODUCT,([^,]+),([^,]+),(\d+),([0-9a-f]{64})$`)
	for _, match := range productLine.FindAllSubmatch(page, -1) {
		if string(match[1]) != version || path.Base(string(match[2])) != name {
			continue
		}
		size, err := strconv.Atoi(string(match[3]))
		if err != nil {
			return product{}, err
		}
		return product{path: string(match[2]), size: size, sha3: string(match[4])}, nil
	}
	return product{}, fmt.Errorf("%v not on %v; give -url and -sha3", name, downloadPage)
}

func versionNumber(version string) (int, error) {
	parts := strings.Split(version, ".")
	if len(parts) != 3 {
		return 0, fmt.Errorf("version %q is not of the form X.Y.Z", version)
	}
	var n [3]int
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 || v > 99 {
			return 0, fmt.Errorf("version %q is not of the form X.Y.Z", version)
		}
		n[i] = v
	}
	return n[0]*1000000 + n[1]*10000 + n[2]*100, nil
}

func (t Target) extract(archive []byte, version string) (map[string][]byte, error) {
	prefix, err := t.innerPrefix(version)
	if err != nil {
		return nil, err
	}
	r, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}

	contents := map[string][]byte{}
	for _, f := range r.File {
		name, ok := strings.CutPrefix(f.Name, prefix)
		if !ok {
			continue
		}
		if !slices.Contains(t.Files, name) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return nil, err
		}
		contents[name] = b
	}

	for _, name := range t.Files {
		if _, ok := contents[name]; !ok {
			return nil, fmt.Errorf("%v%v not in archive", prefix, name)
		}
	}
	return contents, nil
}

func get(client *http.Client, rawURL string) ([]byte, error) {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}
	res, err := client.Get(rawURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("get %v: %v", rawURL, res.Status)
	}
	return io.ReadAll(res.Body)
}

func sha3Hex(b []byte) string {
	sum := sha3.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
