package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"whereis.gall.family/internal/config"
	"whereis.gall.family/internal/store"
	"whereis.gall.family/internal/update"
)

func fakeGitHub(t *testing.T, tag string) string {
	t.Helper()
	assetName, ok := update.AssetName()
	if !ok {
		t.Skip("platform not supported for self-update")
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	content := []byte("UPDATED")
	tw.WriteHeader(&tar.Header{Name: "whereis", Mode: 0755, Size: int64(len(content)), Typeflag: tar.TypeReg}) //nolint:errcheck
	tw.Write(content)                                                                                          //nolint:errcheck
	tw.Close()
	gz.Close()
	archive := buf.Bytes()
	sum := sha256.Sum256(archive)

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
		w.Write([]byte(hex.EncodeToString(sum[:]) + "  " + assetName + "\n")) //nolint:errcheck
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func newUpdateServer(t *testing.T, tag string) (http.Handler, string) {
	t.Helper()
	base := fakeGitHub(t, tag)
	t.Setenv("WHEREIS_UPDATE_API_BASE", base)
	t.Setenv("WHEREIS_UPDATE_DOWNLOAD_BASE", base)

	oldVer := update.Version
	update.Version = "0.1.0"
	t.Cleanup(func() { update.Version = oldVer })

	cfg := config.Defaults()
	cfg.DBPath = t.TempDir() + "/test.db"
	cfg.SessionSecret = "unit-test-session-secret"
	cfg.UpdateEnabled = true

	db, err := store.New(context.Background(), cfg.DBPath)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.CreateAdmin(context.Background(), "admin", "unit-test-password"); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	srv, err := NewServer(db, cfg)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return srv, base
}

func TestUpdateStatusEndpoint(t *testing.T) {
	srv, _ := newUpdateServer(t, "v9.9.9")
	cookies, _ := login(t, srv)

	rec := authedRequest(t, srv, http.MethodGet, "/api/admin/update/status", nil, cookies, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d %s", rec.Code, rec.Body.String())
	}
	var st update.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !st.UpdateAvailable || st.Latest != "9.9.9" {
		t.Fatalf("unexpected status: %+v", st)
	}

	// Unauthenticated must be rejected.
	req := httptest.NewRequest(http.MethodGet, "/api/admin/update/status", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 anonymous, got %d", rec.Code)
	}
}

func TestUpdateApplyUpToDate(t *testing.T) {
	// Latest equals current (0.1.0) -> apply should 409 Conflict.
	srv, _ := newUpdateServer(t, "v0.1.0")
	cookies, csrf := login(t, srv)

	rec := authedRequest(t, srv, http.MethodPost, "/api/admin/update/apply", []byte("{}"), cookies, csrf)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateDisabledNoRoutes(t *testing.T) {
	db, srv := newTestServer(t) // UpdateEnabled false by default
	_ = db
	cookies, _ := login(t, srv)
	rec := authedRequest(t, srv, http.MethodGet, "/api/admin/update/status", nil, cookies, "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when feature disabled, got %d", rec.Code)
	}
}

func TestUpdateStatusTimeout(t *testing.T) {
	// Server unreachable via env pointing at a closed port -> 502.
	t.Setenv("WHEREIS_UPDATE_API_BASE", "http://127.0.0.1:1")
	t.Setenv("WHEREIS_UPDATE_DOWNLOAD_BASE", "http://127.0.0.1:1")
	cfg := config.Defaults()
	cfg.DBPath = t.TempDir() + "/test.db"
	cfg.SessionSecret = "unit-test-session-secret"
	cfg.UpdateEnabled = true
	db, err := store.New(context.Background(), cfg.DBPath)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.CreateAdmin(context.Background(), "admin", "unit-test-password"); err != nil {
		t.Fatalf("create admin: %v", err)
	}
	srv, err := NewServer(db, cfg)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	cookies, _ := login(t, srv)

	start := time.Now()
	rec := authedRequest(t, srv, http.MethodGet, "/api/admin/update/status", nil, cookies, "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on unreachable GitHub, got %d", rec.Code)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("status check hung for %v", time.Since(start))
	}
}
