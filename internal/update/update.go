// Package update implements in-place self-update from GitHub releases.
//
// The flow is deliberately conservative:
//
//  1. Query the GitHub releases API for the latest stable release.
//  2. Compare versions using semver-ish ordering against the build-time
//     injected version (see cmd/whereis main.version).
//  3. Download the tarball for this exact GOOS/GOARCH, verify its sha256
//     against the release's checksums.txt, extract the binary, and swap it
//     into place with atomic renames, keeping a .bak copy for rollback.
//
// Applying an update never restarts the process: a restart_required hint is
// returned so the operator (or supervisor) controls when that happens.
package update

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Values injected by the binary's build or at startup.
var (
	// Version is the semantic version without the leading "v" (from main).
	Version = "dev"
	// Commit is the git SHA of the build (informational).
	Commit = "unknown"
	// buildARM is set via -ldflags from goreleaser's {{ .Arm }} so arm
	// builds can pick their exact release asset (armv5/armv6/armv7).
	buildARM = ""

	// Owner/Repo identify where releases are published.
	Owner = "matthewgall"
	Repo  = "whereis"
)

const (
	maxArchiveBytes = 128 << 20 // 128 MiB download cap
	maxBinaryBytes  = 128 << 20 // 128 MiB extracted binary cap
	binaryName      = "whereis"
)

// ErrUpToDate means the running version is already the latest release.
var ErrUpToDate = errors.New("already up to date")

// ErrUnknownVersion means this build has no release version (dev build).
var ErrUnknownVersion = errors.New("cannot determine current version (development build?)")

// Release models the subset of the GitHub releases API response we need.
type Release struct {
	TagName    string  `json:"tag_name"`
	Prerelease bool    `json:"prerelease"`
	Assets     []Asset `json:"assets"`
}

// Asset is a release attachment.
type Asset struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// Status describes whether an update is available.
type Status struct {
	Current           string `json:"current"`
	Latest            string `json:"latest"`
	UpdateAvailable   bool   `json:"update_available"`
	AssetName         string `json:"asset_name,omitempty"`
	PlatformSupported bool   `json:"platform_supported"`
}

// Result reports a successfully applied update.
type Result struct {
	From            string `json:"from"`
	To              string `json:"to"`
	BackupPath      string `json:"backup_path,omitempty"`
	RestartRequired bool   `json:"restart_required"`
}

// Client talks to the GitHub release endpoints. Bases are overridable via
// env (WHEREIS_UPDATE_API_BASE / WHEREIS_UPDATE_DOWNLOAD_BASE) for tests and
// self-hosted mirrors.
type Client struct {
	APIBase      string
	DownloadBase string
	HTTP         *http.Client
	// ExecutablePath overrides os.Executable() (tests only).
	ExecutablePath string
}

// NewClient builds a Client with production defaults.
func NewClient() *Client {
	c := &Client{
		APIBase:      "https://api.github.com",
		DownloadBase: "https://github.com",
		HTTP:         &http.Client{Timeout: 120 * time.Second},
	}
	if v := strings.TrimRight(os.Getenv("WHEREIS_UPDATE_API_BASE"), "/"); v != "" {
		c.APIBase = v
	}
	if v := strings.TrimRight(os.Getenv("WHEREIS_UPDATE_DOWNLOAD_BASE"), "/"); v != "" {
		c.DownloadBase = v
	}
	return c
}

// Status checks the latest release against the running version.
func (c *Client) Status(ctx context.Context) (*Status, error) {
	rel, err := c.LatestRelease(ctx)
	if err != nil {
		return nil, err
	}
	asset, supported := AssetName()
	st := &Status{
		Current:           Version,
		Latest:            strings.TrimPrefix(rel.TagName, "v"),
		AssetName:         asset,
		PlatformSupported: supported,
	}
	if supported && !rel.Prerelease {
		newer, err := IsNewer(rel.TagName, Version)
		if err == nil {
			st.UpdateAvailable = newer
		}
	}
	return st, nil
}

// LatestRelease fetches the newest non-prerelease release metadata.
func (c *Client) LatestRelease(ctx context.Context) (*Release, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/releases/latest", c.APIBase, Owner, Repo)
	body, err := c.get(ctx, url, 1<<20, "application/vnd.github+json")
	if err != nil {
		return nil, fmt.Errorf("query latest release: %w", err)
	}
	var rel Release
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("decode release info: %w", err)
	}
	if rel.TagName == "" {
		return nil, errors.New("release info missing tag_name")
	}
	return &rel, nil
}

// Apply downloads the release for this platform, verifies its checksum and
// atomically replaces the running binary. A restart is required afterwards;
// this function never restarts the process itself.
func (c *Client) Apply(ctx context.Context) (*Result, error) {
	rel, err := c.LatestRelease(ctx)
	if err != nil {
		return nil, err
	}
	newer, err := IsNewer(rel.TagName, Version)
	if errors.Is(err, ErrUnknownVersion) {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	if !newer {
		return nil, ErrUpToDate
	}
	assetName, supported := AssetName()
	if !supported {
		return nil, fmt.Errorf("self-update not supported on %s/%s", runtime.GOOS, runtime.GOARCH)
	}

	archive, err := c.downloadAsset(ctx, rel.TagName, assetName)
	if err != nil {
		return nil, err
	}
	checksums, err := c.downloadAsset(ctx, rel.TagName, "checksums.txt")
	if err != nil {
		return nil, err
	}
	want, ok := parseChecksum(checksums, assetName)
	if !ok {
		return nil, fmt.Errorf("checksums.txt has no entry for %s", assetName)
	}
	sum := sha256.Sum256(archive)
	if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, want) {
		return nil, fmt.Errorf("checksum mismatch for %s", assetName)
	}
	bin, err := extractBinary(archive, binaryName)
	if err != nil {
		return nil, err
	}

	self, err := c.executablePath()
	if err != nil {
		return nil, err
	}
	backup, err := replaceBinary(self, bin)
	if err != nil {
		return nil, err
	}

	return &Result{
		From:            Version,
		To:              strings.TrimPrefix(rel.TagName, "v"),
		BackupPath:      backup,
		RestartRequired: true,
	}, nil
}

func (c *Client) executablePath() (string, error) {
	exe := c.ExecutablePath
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return "", fmt.Errorf("locate running binary: %w", err)
		}
	}
	return filepath.EvalSymlinks(exe)
}

func (c *Client) downloadAsset(ctx context.Context, tag, name string) ([]byte, error) {
	url := fmt.Sprintf("%s/%s/%s/releases/download/%s/%s", c.DownloadBase, Owner, Repo, tag, name)
	body, err := c.get(ctx, url, maxArchiveBytes, "")
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", name, err)
	}
	return body, nil
}

func (c *Client) get(ctx context.Context, url string, max int64, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	req.Header.Set("User-Agent", binaryName+"-updater/"+Version)
	if tok := os.Getenv("WHEREIS_GITHUB_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: unexpected status %d", url, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, max+1))
}

// replaceBinary writes bin next to exe and swaps it in via renames, keeping a
// .bak copy of the old binary for rollback. Returns the backup path.
func replaceBinary(exe string, bin []byte) (string, error) {
	dir := filepath.Dir(exe)
	info, err := os.Stat(exe)
	if err != nil {
		return "", fmt.Errorf("stat current binary: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".whereis-update-*")
	if err != nil {
		return "", fmt.Errorf("create temp next to %s (is the directory writable?): %w", dir, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after successful rename

	if _, err := tmp.Write(bin); err != nil {
		tmp.Close()
		return "", fmt.Errorf("write new binary: %w", err)
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		tmp.Close()
		return "", fmt.Errorf("chmod new binary: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", fmt.Errorf("sync new binary: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temp: %w", err)
	}

	backup := exe + ".bak"
	_ = os.Remove(backup)
	if err := os.Rename(exe, backup); err != nil {
		return "", fmt.Errorf("move current binary aside: %w", err)
	}
	if err := os.Rename(tmpName, exe); err != nil {
		// Restore the previous binary so the next start still works.
		if rbErr := os.Rename(backup, exe); rbErr != nil {
			return "", fmt.Errorf("install new binary: %w (restore failed too: %v)", err, rbErr)
		}
		return "", fmt.Errorf("install new binary: %w (previous binary restored)", err)
	}
	return backup, nil
}

// AssetName maps the running platform to the release asset produced by
// goreleaser. The second return reports whether self-update is supported at
// all on this platform.
func AssetName() (string, bool) {
	switch runtime.GOOS {
	case "linux", "darwin", "freebsd", "openbsd", "netbsd", "illumos":
	default:
		return "", false
	}
	goarch := runtime.GOARCH
	switch goarch {
	case "amd64":
		goarch = "x86_64"
	case "arm64":
		goarch = "aarch64"
	case "386":
		goarch = "i386"
	case "arm":
		goarch = "armv" + armVariant()
	default:
		// loong64, ppc64le, riscv64, s390x keep their plain GOARCH names.
	}
	return fmt.Sprintf("%s_%s_%s.tar.gz", binaryName, runtime.GOOS, goarch), true
}

var (
	armCPUInfoRe = regexp.MustCompile(`ARMv(\d)`)
	armArchRe    = regexp.MustCompile(`CPU architecture\s*:\s*(\d+)`)
)

// armVariant resolves the ARM instruction set: build-time ldflags first,
// then /proc/cpuinfo, falling back to v7 (the common case).
func armVariant() string {
	if v := strings.TrimSpace(buildARM); v != "" {
		return v
	}
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return "7"
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if m := armArchRe.FindStringSubmatch(line); m != nil {
			return m[1]
		}
		if m := armCPUInfoRe.FindStringSubmatch(line); m != nil {
			return m[1]
		}
	}
	return "7"
}

// parseChecksum finds the sha256 hex for name in a sha256sums-style file.
func parseChecksum(data []byte, name string) (string, bool) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 2 && (fields[1] == name || strings.TrimPrefix(fields[1], "*") == name) {
			return fields[0], true
		}
	}
	return "", false
}

// extractBinary pulls the named regular file out of a .tar.gz payload.
func extractBinary(archive []byte, want string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("open release archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read release archive: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := filepath.Base(hdr.Name)
		if base != want {
			continue
		}
		if hdr.Size > maxBinaryBytes {
			return nil, fmt.Errorf("archive member %s too large (%d bytes)", hdr.Name, hdr.Size)
		}
		out, err := io.ReadAll(io.LimitReader(tr, maxBinaryBytes+1))
		if err != nil {
			return nil, fmt.Errorf("extract %s: %w", want, err)
		}
		if int64(len(out)) > maxBinaryBytes {
			return nil, fmt.Errorf("extracted binary exceeds size limit")
		}
		return out, nil
	}
	return nil, fmt.Errorf("archive does not contain %s", want)
}

// IsNewer reports whether candidate (a release tag like "v1.2.3") is newer
// than current. Unparseable current values (e.g. "dev") yield
// ErrUnknownVersion.
func IsNewer(candidate, current string) (bool, error) {
	c, err := parseVersion(candidate)
	if err != nil {
		return false, fmt.Errorf("invalid release version %q: %w", candidate, err)
	}
	cur, err := parseVersion(current)
	if err != nil {
		return false, ErrUnknownVersion
	}
	for i := 0; i < 3; i++ {
		if c.parts[i] != cur.parts[i] {
			return c.parts[i] > cur.parts[i], nil
		}
	}
	// Equal numbers: a release outranks a prerelease of the same numbers.
	if c.preRelease != cur.preRelease {
		return cur.preRelease, nil
	}
	return false, nil
}

type semver struct {
	parts      [3]int
	preRelease bool
}

func parseVersion(s string) (semver, error) {
	var v semver
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V"))
	if s == "" {
		return v, errors.New("empty version")
	}
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		if s[i] == '-' {
			v.preRelease = true
		}
		s = s[:i]
	}
	pieces := strings.Split(s, ".")
	if len(pieces) > 3 {
		return v, fmt.Errorf("too many version components in %q", s)
	}
	for i, p := range pieces {
		n, err := strconv.Atoi(p)
		if err != nil {
			return v, fmt.Errorf("non-numeric component %q", p)
		}
		if n < 0 {
			return v, errors.New("negative version component")
		}
		v.parts[i] = n
	}
	return v, nil
}
