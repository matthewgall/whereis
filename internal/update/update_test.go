package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestIsNewer(t *testing.T) {
	cases := []struct {
		candidate, current string
		want               bool
		wantErr            bool
	}{
		{"v0.2.0", "0.1.0", true, false},
		{"v0.1.0", "0.1.0", false, false},
		{"v0.0.9", "0.1.0", false, false},
		{"v1.0.0", "0.9.9", true, false},
		{"v1.10.0", "v1.9.0", true, false},
		{"v1.0.0", "0.99.99", true, false},
		{"v1.0.0-rc1", "1.0.0", false, false}, // prerelease of same numbers is not newer
		{"v1.0.0", "1.0.0-rc1", true, false},  // release outranks its own rc
		{"v1.0", "0.9.0", true, false},        // missing patch ok
		{"dev", "0.1.0", false, true},         // invalid candidate
		{"v1.0.0", "dev", false, false},       // current unknown -> (false, ErrUnknownVersion)
	}
	for _, tc := range cases {
		got, err := IsNewer(tc.candidate, tc.current)
		if tc.wantErr {
			if err == nil {
				t.Errorf("IsNewer(%q,%q): expected error, got %v", tc.candidate, tc.current, got)
			}
			continue
		}
		if errors.Is(err, ErrUnknownVersion) {
			if tc.current != "dev" {
				t.Errorf("IsNewer(%q,%q): unexpected unknown-version error", tc.candidate, tc.current)
			}
			continue
		}
		if err != nil {
			t.Errorf("IsNewer(%q,%q): unexpected error %v", tc.candidate, tc.current, err)
			continue
		}
		if got != tc.want {
			t.Errorf("IsNewer(%q,%q) = %v, want %v", tc.candidate, tc.current, got, tc.want)
		}
	}
}

func TestParseChecksum(t *testing.T) {
	data := []byte("aaa  whereis_linux_x86_64.tar.gz\nbbb  checksums.txt\nccc *whereis_darwin_x86_64.tar.gz\n")
	if got, ok := parseChecksum(data, "whereis_linux_x86_64.tar.gz"); !ok || got != "aaa" {
		t.Fatalf("plain entry: got %q,%v", got, ok)
	}
	if got, ok := parseChecksum(data, "whereis_darwin_x86_64.tar.gz"); !ok || got != "ccc" {
		t.Fatalf("star entry: got %q,%v", got, ok)
	}
	if _, ok := parseChecksum(data, "missing"); ok {
		t.Fatal("expected missing asset to report not found")
	}
}

// makeArchive builds a tar.gz containing the named files.
func makeArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: "./" + name, Mode: 0755, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestExtractBinary(t *testing.T) {
	archive := makeArchive(t, map[string][]byte{
		"whereis": []byte("NEWBIN"),
		"README":  []byte("docs"),
	})
	got, err := extractBinary(archive, "whereis")
	if err != nil || string(got) != "NEWBIN" {
		t.Fatalf("extractBinary = %q, %v", got, err)
	}
	if _, err := extractBinary(archive, "nope"); err == nil {
		t.Fatal("expected error for missing member")
	}
	if _, err := extractBinary([]byte("not gzip"), "whereis"); err == nil {
		t.Fatal("expected error for non-gzip payload")
	}
}

func TestAssetName(t *testing.T) {
	name, ok := AssetName()
	if !ok {
		t.Skip("platform not supported for self-update")
	}
	if name[:len("whereis_")] != "whereis_" || filepath.Ext(name) != ".gz" {
		t.Fatalf("unexpected asset name shape: %q", name)
	}
}

func newFakeRelease(t *testing.T, tag, binaryContent string) (assetName string, releaseJSON []byte) {
	t.Helper()
	assetName, ok := AssetName()
	if !ok {
		t.Skip("platform not supported for self-update")
	}
	archive := makeArchive(t, map[string][]byte{"whereis": []byte(binaryContent)})
	sum := sha256.Sum256(archive)
	checksums := hex.EncodeToString(sum[:]) + "  " + assetName + "\n"

	mux := http.NewServeMux()
	mux.HandleFunc("/repos/matthewgall/whereis/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck
			"tag_name": tag,
			"assets":   []map[string]any{{"name": assetName}, {"name": "checksums.txt"}},
		})
	})
	mux.HandleFunc("/matthewgall/whereis/releases/download/"+tag+"/"+assetName, func(w http.ResponseWriter, r *http.Request) {
		w.Write(archive) //nolint:errcheck
	})
	mux.HandleFunc("/matthewgall/whereis/releases/download/"+tag+"/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(checksums)) //nolint:errcheck
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return assetName, []byte(srv.URL)
}

func withTestClient(t *testing.T, baseURL string) *Client {
	t.Helper()
	c := &Client{
		APIBase:      baseURL,
		DownloadBase: baseURL,
		HTTP:         srvHTTPClient(),
	}
	return c
}

func srvHTTPClient() *http.Client { return &http.Client{} }

func TestStatusAndApply(t *testing.T) {
	assetName, base := newFakeRelease(t, "v9.9.9", "FRESHBINARY")
	baseURL := string(base)

	oldVer := Version
	Version = "0.1.0"
	t.Cleanup(func() { Version = oldVer })

	dir := t.TempDir()
	exe := filepath.Join(dir, "whereis")
	if err := os.WriteFile(exe, []byte("OLDBINARY"), 0755); err != nil {
		t.Fatal(err)
	}

	c := withTestClient(t, baseURL)
	c.ExecutablePath = exe

	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !st.UpdateAvailable || st.Latest != "9.9.9" || st.Current != "0.1.0" || st.AssetName != assetName {
		t.Fatalf("unexpected status: %+v", st)
	}

	res, err := c.Apply(context.Background())
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if res.To != "9.9.9" || res.From != "0.1.0" || !res.RestartRequired {
		t.Fatalf("unexpected result: %+v", res)
	}
	got, err := os.ReadFile(exe)
	if err != nil || string(got) != "FRESHBINARY" {
		t.Fatalf("binary not replaced: %q, %v", got, err)
	}
	bak, err := os.ReadFile(exe + ".bak")
	if err != nil || string(bak) != "OLDBINARY" {
		t.Fatalf("backup missing/incorrect: %q, %v", bak, err)
	}
	info, err := os.Stat(exe)
	if err != nil || info.Mode().Perm()&0100 == 0 {
		t.Fatalf("expected executable mode, got %v", info.Mode())
	}

	// Second apply: already up to date.
	Version = "9.9.9"
	if _, err := c.Apply(context.Background()); !errors.Is(err, ErrUpToDate) {
		t.Fatalf("expected ErrUpToDate, got %v", err)
	}
}

func TestApplyChecksumMismatch(t *testing.T) {
	assetName, _ := newFakeRelease(t, "v9.9.9", "FRESHBINARY")

	// Serve a tampered archive under the asset name while checksums stay original.
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/matthewgall/whereis/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{ //nolint:errcheck
			"tag_name": "v9.9.9",
			"assets":   []map[string]any{{"name": assetName}, {"name": "checksums.txt"}},
		})
	})
	origSum := sha256.Sum256(makeArchive(t, map[string][]byte{"whereis": []byte("FRESHBINARY")}))
	mux.HandleFunc("/matthewgall/whereis/releases/download/v9.9.9/"+assetName, func(w http.ResponseWriter, r *http.Request) {
		w.Write(makeArchive(t, map[string][]byte{"whereis": []byte("EVILBINARY")})) //nolint:errcheck
	})
	mux.HandleFunc("/matthewgall/whereis/releases/download/v9.9.9/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(hex.EncodeToString(origSum[:]) + "  " + assetName + "\n")) //nolint:errcheck
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	oldVer := Version
	Version = "0.1.0"
	t.Cleanup(func() { Version = oldVer })

	dir := t.TempDir()
	exe := filepath.Join(dir, "whereis")
	if err := os.WriteFile(exe, []byte("OLDBINARY"), 0755); err != nil {
		t.Fatal(err)
	}

	c := withTestClient(t, srv.URL)
	c.ExecutablePath = exe
	_, err := c.Apply(context.Background())
	if err == nil || !bytes.Contains([]byte(err.Error()), []byte("checksum mismatch")) {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}
	got, _ := os.ReadFile(exe)
	if string(got) != "OLDBINARY" {
		t.Fatal("binary must be untouched after verification failure")
	}
}
