package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"whereis.gall.family/internal/config"
	"whereis.gall.family/internal/store"
)

func newTestServer(t *testing.T) (*store.Store, http.Handler) {
	t.Helper()
	cfg := config.Defaults()
	cfg.DBPath = t.TempDir() + "/test.db"
	cfg.SessionSecret = "unit-test-session-secret"
	cfg.SiteTitle = "Where Is"
	cfg.StaleTimeout = 30 * time.Minute
	cfg.ObfuscatePublicLocations = false
	cfg.LocationHistoryRetention = 90 * 24 * time.Hour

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
	return db, srv
}

func login(t *testing.T, srv http.Handler) ([]*http.Cookie, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/admin/login", bytes.NewBufferString("username=admin&password=unit-test-password"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login failed: status %d %s", rec.Code, rec.Body.String())
	}
	csrf := rec.Header().Get("X-CSRF-Token")
	if csrf == "" {
		t.Fatal("missing csrf token in login response")
	}
	return rec.Result().Cookies(), csrf
}

func authedRequest(t *testing.T, srv http.Handler, method, path string, body []byte, cookies []*http.Cookie, csrf string) *httptest.ResponseRecorder {
	t.Helper()
	var bodyReader *bytes.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	} else {
		bodyReader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, bodyReader)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func createTestPerson(t *testing.T, srv http.Handler, cookies []*http.Cookie, csrf, name, color string) store.Person {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"name": name, "color": color})
	rec := authedRequest(t, srv, http.MethodPost, "/api/admin/people", body, cookies, csrf)
	if rec.Code != http.StatusOK {
		t.Fatalf("create person failed: %d %s", rec.Code, rec.Body.String())
	}
	var person store.Person
	if err := json.Unmarshal(rec.Body.Bytes(), &person); err != nil {
		t.Fatalf("decode person: %v", err)
	}
	return person
}

func createTestCredential(t *testing.T, srv http.Handler, cookies []*http.Cookie, csrf string, personID int64, label, provider, deviceID string, isTest bool) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"person_id": personID, "label": label, "provider": provider, "device_id": deviceID, "is_test": isTest})
	rec := authedRequest(t, srv, http.MethodPost, "/api/admin/credentials", body, cookies, csrf)
	if rec.Code != http.StatusOK {
		t.Fatalf("create credential failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode credential: %v", err)
	}
	return resp.Token
}

func TestHealthz(t *testing.T) {
	_, srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"status":"ok"`)) {
		t.Fatalf("expected ok status, got %s", rec.Body.String())
	}
}

func TestPublicMap(t *testing.T) {
	_, srv := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("Where Is")) {
		t.Fatal("missing page title")
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("No locations yet")) {
		t.Fatal("missing empty-state message")
	}
}

func TestPublicMapWithLocations(t *testing.T) {
	db, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	person := createTestPerson(t, srv, cookies, csrf, "Alice", "#ff0000")
	token := createTestCredential(t, srv, cookies, csrf, person.ID, "phone", "owntracks", "", false)

	report := store.OwnTracksReport{Type: "location", Lat: 40.7128, Lon: -74.006, Acc: 10, Batt: 80, Tst: time.Now().Unix()}
	body, _ := json.Marshal(report)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/owntracks", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("No locations yet")) {
		t.Fatal("empty-state should not appear when locations exist")
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte("id=\"map\"")) {
		t.Fatal("map should be rendered when locations exist")
	}

	_ = db
}

func TestPublicMapRequiresAuth(t *testing.T) {
	cfg := config.Defaults()
	cfg.DBPath = t.TempDir() + "/test.db"
	cfg.SessionSecret = "unit-test-session-secret"
	cfg.SiteTitle = "Where Is"
	cfg.ObfuscatePublicLocations = false
	cfg.PublicMapRequiresAuth = true

	db, err := store.New(context.Background(), cfg.DBPath)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	srv, err := NewServer(db, cfg)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	t.Run("html redirects to login", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("expected 303, got %d", rec.Code)
		}
		loc := rec.Header().Get("Location")
		if loc != "/admin/login" {
			t.Fatalf("expected redirect to /admin/login, got %q", loc)
		}
	})

	t.Run("api returns 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/locations", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
	})
}

func TestWebhookGPSAccuracy(t *testing.T) {
	db, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	body, _ := json.Marshal(map[string]any{"name": "Alice", "color": "#ff0000"})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/people", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var person store.Person
	_ = json.Unmarshal(rec.Body.Bytes(), &person)

	body, _ = json.Marshal(map[string]any{"person_id": person.ID, "label": "phone", "provider": "webhook"})
	req = httptest.NewRequest(http.MethodPost, "/api/admin/credentials", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var credResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &credResp)

	payload := map[string]any{
		"latitude":     40.7128,
		"longitude":    -74.006,
		"gps_accuracy": 42.5,
		"battery":      80,
	}
	body, _ = json.Marshal(payload)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook/"+strconv.FormatInt(person.ID, 10)+"?token="+url.QueryEscape(credResp.Token), bytes.NewReader(body))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d %s", rec.Code, rec.Body.String())
	}

	locs, err := db.LatestLocations(context.Background(), time.Hour, true)
	if err != nil {
		t.Fatalf("latest locations: %v", err)
	}
	if len(locs) != 1 {
		t.Fatalf("expected 1 location, got %d", len(locs))
	}
	if locs[0].Location == nil {
		t.Fatal("expected location")
	}
	if locs[0].Location.Accuracy != 42.5 {
		t.Fatalf("expected accuracy 42.5, got %f", locs[0].Location.Accuracy)
	}
}

func TestAdminSeesHiddenOnPublicMap(t *testing.T) {
	db, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	body, _ := json.Marshal(map[string]any{"name": "Alice", "color": "#ff0000"})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/people", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var person store.Person
	_ = json.Unmarshal(rec.Body.Bytes(), &person)

	body, _ = json.Marshal(map[string]any{"hidden": true})
	req = httptest.NewRequest(http.MethodPatch, "/api/admin/people/"+strconv.FormatInt(person.ID, 10), bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	// Anonymous request should not see Alice.
	req = httptest.NewRequest(http.MethodGet, "/api/locations", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var publicLocs []store.PersonLocation
	_ = json.Unmarshal(rec.Body.Bytes(), &publicLocs)
	if len(publicLocs) != 0 {
		t.Fatalf("expected 0 public locations for anonymous, got %d", len(publicLocs))
	}

	// Admin request should see Alice.
	req = httptest.NewRequest(http.MethodGet, "/api/locations", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var adminLocs []store.PersonLocation
	_ = json.Unmarshal(rec.Body.Bytes(), &adminLocs)
	if len(adminLocs) != 1 {
		t.Fatalf("expected 1 location for admin, got %d", len(adminLocs))
	}

	_ = db
}

func TestHiddenPersonExcludedFromPublicMap(t *testing.T) {
	db, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	body, _ := json.Marshal(map[string]any{"name": "Alice", "color": "#ff0000"})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/people", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var person store.Person
	_ = json.Unmarshal(rec.Body.Bytes(), &person)

	// Create credential and send a location report.
	body, _ = json.Marshal(map[string]any{"person_id": person.ID, "label": "phone", "provider": "owntracks"})
	req = httptest.NewRequest(http.MethodPost, "/api/admin/credentials", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var credResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &credResp)

	report := store.OwnTracksReport{Type: "location", Lat: 40.7128, Lon: -74.006, Acc: 10, Batt: 80, Tst: time.Now().Unix()}
	body, _ = json.Marshal(report)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/owntracks", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+credResp.Token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	// Public map should show Alice.
	req = httptest.NewRequest(http.MethodGet, "/api/locations", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var locs []store.PersonLocation
	_ = json.Unmarshal(rec.Body.Bytes(), &locs)
	if len(locs) != 1 {
		t.Fatalf("expected 1 public location, got %d", len(locs))
	}

	// Hide Alice.
	body, _ = json.Marshal(map[string]any{"hidden": true})
	req = httptest.NewRequest(http.MethodPatch, "/api/admin/people/"+strconv.FormatInt(person.ID, 10), bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 hiding person, got %d", rec.Code)
	}

	// Public map should no longer show Alice.
	req = httptest.NewRequest(http.MethodGet, "/api/locations", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	locs = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &locs)
	if len(locs) != 0 {
		t.Fatalf("expected 0 public locations after hiding, got %d", len(locs))
	}

	_ = db
}

func TestPersonHistory(t *testing.T) {
	db, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	body, _ := json.Marshal(map[string]any{"name": "Alice", "color": "#ff0000"})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/people", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var person store.Person
	_ = json.Unmarshal(rec.Body.Bytes(), &person)

	now := time.Now().UTC()
	if err := db.InsertLocation(context.Background(), &store.Location{
		PersonID:  person.ID,
		Latitude:  40.7128,
		Longitude: -74.006,
		Timestamp: now.Add(-30 * time.Minute),
		Source:    "test",
	}); err != nil {
		t.Fatalf("insert location: %v", err)
	}

	from := now.Add(-time.Hour).Format(time.RFC3339)
	to := now.Format(time.RFC3339)
	req = httptest.NewRequest(http.MethodGet, "/api/admin/people/"+strconv.FormatInt(person.ID, 10)+"/history?from="+url.QueryEscape(from)+"&to="+url.QueryEscape(to), nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var locs []store.Location
	if err := json.Unmarshal(rec.Body.Bytes(), &locs); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if len(locs) != 1 {
		t.Fatalf("expected 1 location, got %d", len(locs))
	}
}

func TestCreatePersonValidation(t *testing.T) {
	_, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	cases := []struct {
		name string
		body map[string]any
		code int
	}{
		{"missing name", map[string]any{"color": "#ff0000"}, http.StatusBadRequest},
		{"invalid color", map[string]any{"name": "Dave", "color": "red"}, http.StatusBadRequest},
		{"valid", map[string]any{"name": "Dave", "color": "#ff0000"}, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(tc.body)
			rec := authedRequest(t, srv, http.MethodPost, "/api/admin/people", body, cookies, csrf)
			if rec.Code != tc.code {
				t.Fatalf("expected %d, got %d %s", tc.code, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestAdminDeleteAndUpdate(t *testing.T) {
	db, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	// Create a second admin.
	body, _ := json.Marshal(map[string]any{"username": "bob", "password": "unit-test-password-bob"})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/admins", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrf)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("create admin failed: %d %s", rec.Code, rec.Body.String())
	}

	admins, err := db.ListAdmins(context.Background())
	if err != nil {
		t.Fatalf("list admins: %v", err)
	}
	if len(admins) != 2 {
		t.Fatalf("expected 2 admins, got %d", len(admins))
	}
	bobID := admins[1].ID

	// Change bob's password.
	body, _ = json.Marshal(map[string]any{"password": "unit-test-password-new"})
	req = httptest.NewRequest(http.MethodPatch, "/api/admin/admins/"+strconv.FormatInt(bobID, 10), bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrf)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("update admin failed: %d %s", rec.Code, rec.Body.String())
	}

	// Delete bob.
	req = httptest.NewRequest(http.MethodDelete, "/api/admin/admins/"+strconv.FormatInt(bobID, 10), nil)
	req.Header.Set("X-CSRF-Token", csrf)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete admin failed: %d %s", rec.Code, rec.Body.String())
	}

	admins, err = db.ListAdmins(context.Background())
	if err != nil {
		t.Fatalf("list admins after delete: %v", err)
	}
	if len(admins) != 1 {
		t.Fatalf("expected 1 admin after delete, got %d", len(admins))
	}

	// Cannot delete the last admin.
	req = httptest.NewRequest(http.MethodDelete, "/api/admin/admins/"+strconv.FormatInt(admins[0].ID, 10), nil)
	req.Header.Set("X-CSRF-Token", csrf)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 deleting last admin, got %d", rec.Code)
	}

	_ = db
}

func TestCSRFProtection(t *testing.T) {
	_, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	body, _ := json.Marshal(map[string]any{"name": "Alice", "color": "#ff0000"})

	// Missing CSRF token should be rejected.
	req := httptest.NewRequest(http.MethodPost, "/api/admin/people", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without csrf, got %d", rec.Code)
	}

	// Wrong CSRF token should be rejected.
	req = httptest.NewRequest(http.MethodPost, "/api/admin/people", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", "bad-token")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 with bad csrf, got %d", rec.Code)
	}

	// Correct CSRF token should succeed.
	req = httptest.NewRequest(http.MethodPost, "/api/admin/people", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrf)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with csrf, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestAdminRequiresAuth(t *testing.T) {
	_, srv := newTestServer(t)

	t.Run("html redirects to login", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("expected 303, got %d", rec.Code)
		}
		loc := rec.Header().Get("Location")
		if loc != "/admin/login" {
			t.Fatalf("expected redirect to /admin/login, got %q", loc)
		}
	})

	t.Run("api returns 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/admin/people", nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
	})
}

// sseRecorder is a goroutine-safe stand-in for httptest.ResponseRecorder:
// the SSE handler keeps writing until its request context is cancelled, so
// reads must not race with the handler goroutine.
type sseRecorder struct {
	mu     sync.Mutex
	body   bytes.Buffer
	header http.Header
}

func (r *sseRecorder) Header() http.Header {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.header == nil {
		r.header = http.Header{}
	}
	return r.header
}

func (r *sseRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.Write(p)
}

func (r *sseRecorder) WriteHeader(int) {}

func (r *sseRecorder) Flush() {}

func (r *sseRecorder) snapshot() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

// waitFor polls cond until it is true or the deadline passes.
func waitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting: %s", msg)
}

func TestSSEEvents(t *testing.T) {
	db, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	person := createTestPerson(t, srv, cookies, csrf, "Alice", "#ff0000")
	token := createTestCredential(t, srv, cookies, csrf, person.ID, "phone", "owntracks", "", false)

	// Start the SSE stream in the background with a cancellable context so
	// the handler goroutine ends deterministically.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel() })
	sseReq := httptest.NewRequest(http.MethodGet, "/api/events", nil).WithContext(ctx)
	sseRec := &sseRecorder{}
	done := make(chan struct{})
	go func() {
		srv.ServeHTTP(sseRec, sseReq)
		close(done)
	}()
	t.Cleanup(func() {
		<-done
	})

	// The initial ":ok" comment proves the client is subscribed, removing
	// the race where an earlier ingest could beat registration entirely.
	waitFor(t, 2*time.Second, func() bool { return strings.Contains(sseRec.snapshot(), ":ok") }, "sse subscription (:ok)")

	// Send a location report.
	report := store.OwnTracksReport{Type: "location", Lat: 40.7128, Lon: -74.006, Acc: 15, Batt: 80, Tst: time.Now().Unix()}
	body, _ := json.Marshal(report)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/owntracks", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", rec.Code)
	}

	waitFor(t, 2*time.Second, func() bool { return strings.Contains(sseRec.snapshot(), "data:") }, "sse data event")
	stream := sseRec.snapshot()
	if !strings.Contains(stream, "Alice") {
		t.Fatal("expected event to contain person name")
	}
	if !strings.Contains(stream, "40.7128") {
		t.Fatal("expected event to contain latitude")
	}

	// Cancelling must unblock the handler.
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("sse handler did not stop after context cancellation")
	}

	_ = db
}

func TestRateLimiting(t *testing.T) {
	cfg := config.Defaults()
	cfg.DBPath = t.TempDir() + "/test.db"
	cfg.SessionSecret = "unit-test-session-secret"
	// Refill must be negligible within the test window; burst alone gates.
	cfg.RateLimit.Login.Rate = 0.01
	cfg.RateLimit.Login.Burst = 1
	cfg.RateLimit.Ingest.Rate = 0.01
	cfg.RateLimit.Ingest.Burst = 1

	db, err := store.New(context.Background(), cfg.DBPath)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_ = db.CreateAdmin(context.Background(), "admin", "unit-test-password")

	srv, err := NewServer(db, cfg)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	t.Run("login rate limited", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/admin/login", bytes.NewBufferString("username=admin&password=unit-test-password"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("first login expected 303, got %d", rec.Code)
		}

		// Second request from same IP should be rate limited.
		req = httptest.NewRequest(http.MethodPost, "/admin/login", bytes.NewBufferString("username=admin&password=unit-test-password"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429, got %d", rec.Code)
		}
	})
}

func TestOwnTracksIngestion(t *testing.T) {
	db, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	// Create person
	body, _ := json.Marshal(map[string]any{"name": "Alice", "color": "#ff0000"})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/people", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create person failed: %d %s", rec.Code, rec.Body.String())
	}
	var person store.Person
	if err := json.Unmarshal(rec.Body.Bytes(), &person); err != nil {
		t.Fatalf("decode person: %v", err)
	}

	// Create credential
	body, _ = json.Marshal(map[string]any{"person_id": person.ID, "label": "phone", "provider": "owntracks"})
	req = httptest.NewRequest(http.MethodPost, "/api/admin/credentials", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create credential failed: %d %s", rec.Code, rec.Body.String())
	}
	var credResp struct {
		Token      string                 `json:"token"`
		Credential store.DeviceCredential `json:"credential"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &credResp); err != nil {
		t.Fatalf("decode credential: %v", err)
	}

	// Send OwnTracks report
	report := store.OwnTracksReport{Type: "location", Lat: 40.7128, Lon: -74.006, Acc: 10, Batt: 80, Tst: time.Now().Unix()}
	body, _ = json.Marshal(report)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/owntracks", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+credResp.Token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d %s", rec.Code, rec.Body.String())
	}

	// Verify latest location
	req = httptest.NewRequest(http.MethodGet, "/api/locations", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var locs []store.PersonLocation
	if err := json.Unmarshal(rec.Body.Bytes(), &locs); err != nil {
		t.Fatalf("decode locations: %v", err)
	}
	if len(locs) != 1 {
		t.Fatalf("expected 1 location, got %d", len(locs))
	}
	if locs[0].Location == nil {
		t.Fatalf("expected location, got %+v", locs)
	}
	if locs[0].Location.Latitude != 40.7128 {
		t.Fatalf("expected lat 40.7128, got %f", locs[0].Location.Latitude)
	}

	// Verify credential last_used was updated
	creds, err := db.ListDeviceCredentials(context.Background())
	if err != nil {
		t.Fatalf("list credentials: %v", err)
	}
	if len(creds) != 1 || creds[0].LastUsed == nil {
		t.Fatal("expected credential last_used to be set")
	}
}

func TestTraccarIngestion(t *testing.T) {
	_, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	body, _ := json.Marshal(map[string]any{"name": "Bob", "color": "#00ff00"})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/people", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var person store.Person
	_ = json.Unmarshal(rec.Body.Bytes(), &person)

	body, _ = json.Marshal(map[string]any{"person_id": person.ID, "label": "tracker", "provider": "traccar"})
	req = httptest.NewRequest(http.MethodPost, "/api/admin/credentials", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var credResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &credResp)

	req = httptest.NewRequest(http.MethodPost, "/api/v1/traccar?lat=51.5074&lon=-0.1278&batt=75", nil)
	req.Header.Set("Authorization", "Bearer "+credResp.Token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/locations", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var locs []store.PersonLocation
	_ = json.Unmarshal(rec.Body.Bytes(), &locs)
	if len(locs) != 1 || locs[0].Location == nil {
		t.Fatal("expected one location")
	}
	if locs[0].Location.Source != "traccar" {
		t.Fatalf("expected source traccar, got %s", locs[0].Location.Source)
	}
}

func TestWebhookIngestion(t *testing.T) {
	_, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	body, _ := json.Marshal(map[string]any{"name": "Carol", "color": "#0000ff"})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/people", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var person store.Person
	_ = json.Unmarshal(rec.Body.Bytes(), &person)

	body, _ = json.Marshal(map[string]any{"person_id": person.ID, "label": "ha", "provider": "webhook"})
	req = httptest.NewRequest(http.MethodPost, "/api/admin/credentials", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var credResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &credResp)

	payload := store.HomeAssistantWebhook{Latitude: 48.8566, Longitude: 2.3522, Battery: 60}
	body, _ = json.Marshal(payload)
	req = httptest.NewRequest(http.MethodPost, "/api/v1/webhook/"+strconv.FormatInt(person.ID, 10)+"?token="+credResp.Token, bytes.NewReader(body))
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/locations", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var locs []store.PersonLocation
	_ = json.Unmarshal(rec.Body.Bytes(), &locs)
	if len(locs) != 1 || locs[0].Location == nil {
		t.Fatal("expected one location")
	}
	if locs[0].Location.Source != "webhook" {
		t.Fatalf("expected source webhook, got %s", locs[0].Location.Source)
	}
}

func TestInvalidCoordinatesRejected(t *testing.T) {
	_, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	body, _ := json.Marshal(map[string]any{"name": "Dave", "color": "#ffffff"})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/people", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var person store.Person
	_ = json.Unmarshal(rec.Body.Bytes(), &person)

	body, _ = json.Marshal(map[string]any{"person_id": person.ID, "label": "bad", "provider": "traccar"})
	req = httptest.NewRequest(http.MethodPost, "/api/admin/credentials", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var credResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &credResp)

	req = httptest.NewRequest(http.MethodPost, "/api/v1/traccar?lat=999&lon=999", nil)
	req.Header.Set("Authorization", "Bearer "+credResp.Token)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
}

func TestTestCredentialTraccar(t *testing.T) {
	db, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	person := createTestPerson(t, srv, cookies, csrf, "Tester", "#ff0000")
	token := createTestCredential(t, srv, cookies, csrf, person.ID, "traccar-debug", "traccar", "", true)

	// Send a Traccar-style request; it should be logged but not update the person's location.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/traccar?lat=51.5074&lon=-0.1278&batt=75", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d %s", rec.Code, rec.Body.String())
	}

	// The public map should still have no locations for this person.
	req = httptest.NewRequest(http.MethodGet, "/api/locations", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var locs []store.PersonLocation
	_ = json.Unmarshal(rec.Body.Bytes(), &locs)
	if len(locs) != 1 || locs[0].Location != nil {
		t.Fatalf("test credential should not create a location, got %+v", locs)
	}

	// Fetch the credential ID from the database.
	creds, err := db.ListDeviceCredentials(context.Background())
	if err != nil {
		t.Fatalf("list credentials: %v", err)
	}
	if len(creds) != 1 {
		t.Fatalf("expected 1 credential, got %d", len(creds))
	}
	if creds[0].LastUsed == nil {
		t.Fatal("expected test credential last_used to be updated")
	}
	credID := creds[0].ID

	// Admin should be able to retrieve the captured test log.
	req = httptest.NewRequest(http.MethodGet, "/api/admin/credentials/"+strconv.FormatInt(credID, 10)+"/test-logs", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	req.Header.Set("X-CSRF-Token", csrf)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d %s", rec.Code, rec.Body.String())
	}
	var logs []store.TestLog
	if err := json.Unmarshal(rec.Body.Bytes(), &logs); err != nil {
		t.Fatalf("decode logs: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected 1 test log, got %d", len(logs))
	}
	if logs[0].Method != "POST" {
		t.Fatalf("expected POST method in log, got %s", logs[0].Method)
	}
	if !strings.Contains(logs[0].Query, "lat=51.5074") {
		t.Fatalf("expected query to contain lat, got %s", logs[0].Query)
	}
}

func TestHealthzUnavailable(t *testing.T) {
	cfg := config.Defaults()
	cfg.DBPath = t.TempDir() + "/test.db"

	db, err := store.New(context.Background(), cfg.DBPath)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	_ = db.Close()

	srv, err := NewServer(db, cfg)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rec.Code)
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"status":"db error`)) {
		t.Fatalf("expected db error status, got %s", rec.Body.String())
	}
}

func TestPersonHistoryInvalidRange(t *testing.T) {
	_, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	person := createTestPerson(t, srv, cookies, csrf, "Alice", "#ff0000")
	from := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	to := time.Now().UTC().Format(time.RFC3339)
	path := "/api/admin/people/" + strconv.FormatInt(person.ID, 10) + "/history?from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to)
	rec := authedRequest(t, srv, http.MethodGet, path, nil, cookies, csrf)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for inverted range, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestTrustedProxyRateLimit(t *testing.T) {
	cfg := config.Defaults()
	cfg.DBPath = t.TempDir() + "/test.db"
	cfg.SessionSecret = "unit-test-session-secret"
	// Slow refill keeps this deterministic even under -race slowness.
	cfg.RateLimit.Login.Rate = 0.01
	cfg.RateLimit.Login.Burst = 1
	cfg.TrustedProxies = []string{"192.0.2.1/32"}

	db, err := store.New(context.Background(), cfg.DBPath)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_ = db.CreateAdmin(context.Background(), "admin", "unit-test-password")

	srv, err := NewServer(db, cfg)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	makeReq := func(xff string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/admin/login", bytes.NewBufferString("username=admin&password=unit-test-password"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-Forwarded-For", xff)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// First client IP should be allowed.
	if rec := makeReq("203.0.113.5"); rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 for first client, got %d", rec.Code)
	}
	// A different spoofed client IP should also be allowed because the
	// limiter now uses X-Forwarded-From from the trusted proxy.
	if rec := makeReq("203.0.113.6"); rec.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 for second client, got %d", rec.Code)
	}
	// Repeating the first client should now be rate limited.
	if rec := makeReq("203.0.113.5"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for repeated client, got %d", rec.Code)
	}
}

func TestTraccarQueryToken(t *testing.T) {
	_, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	person := createTestPerson(t, srv, cookies, csrf, "Traccar", "#ff0000")
	token := createTestCredential(t, srv, cookies, csrf, person.ID, "tracker", "traccar", "", false)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/traccar?lat=51.5074&lon=-0.1278&batt=75&token="+url.QueryEscape(token), nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 with query token, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestTraccarJSONDeviceID(t *testing.T) {
	db, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	person := createTestPerson(t, srv, cookies, csrf, "TrackerJSON", "#ff0000")
	_ = createTestCredential(t, srv, cookies, csrf, person.ID, "tracker-json", "traccar", "51023984", false)

	ts := time.Now().UTC().Format(time.RFC3339Nano)
	payload := fmt.Sprintf(`{
  "location": {
    "timestamp": %q,
    "coords": {
      "latitude": 51.5121417,
      "longitude": -3.6014053,
      "accuracy": 17.59,
      "speed": -1,
      "heading": -1,
      "altitude": 120.8
    },
    "is_moving": false,
    "odometer": 0,
    "battery": {"level": 0.93, "is_charging": true},
    "activity": {"type": "still"},
    "extras": {},
    "_": "&id=51023984&lat=51.5121417&lon=-3.6014053&timestamp=2026-07-03T17:48:56.203Z&",
    "manual": true
  },
  "device_id": "51023984"
}`, ts)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/traccar", bytes.NewReader([]byte(payload)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/locations", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var locs []store.PersonLocation
	_ = json.Unmarshal(rec.Body.Bytes(), &locs)
	if len(locs) != 1 || locs[0].Location == nil {
		t.Fatalf("expected one location, got %+v", locs)
	}
	loc := locs[0].Location
	if loc.Latitude != 51.5121417 {
		t.Fatalf("expected lat 51.5121417, got %f", loc.Latitude)
	}
	if loc.Longitude != -3.6014053 {
		t.Fatalf("expected lon -3.6014053, got %f", loc.Longitude)
	}
	if loc.Accuracy != 17.59 {
		t.Fatalf("expected accuracy 17.59, got %f", loc.Accuracy)
	}
	if loc.Altitude != 120.8 {
		t.Fatalf("expected altitude 120.8, got %f", loc.Altitude)
	}
	if loc.Battery != 93 {
		t.Fatalf("expected battery 93, got %d", loc.Battery)
	}

	// The credential's last_used should be updated even for test credentials.
	creds, err := db.ListDeviceCredentials(context.Background())
	if err != nil {
		t.Fatalf("list credentials: %v", err)
	}
	if len(creds) != 1 || creds[0].LastUsed == nil {
		t.Fatalf("expected credential last_used to be set, got %+v", creds)
	}
}

func TestRequestBin(t *testing.T) {
	cfg := config.Defaults()
	cfg.DBPath = t.TempDir() + "/test.db"
	cfg.RequestBinEnabled = true

	db, err := store.New(context.Background(), cfg.DBPath)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	srv, err := NewServer(db, cfg)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	payload := `{"hello":"world"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/bin/traccar/test?foo=bar", bytes.NewReader([]byte(payload)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Something", "value")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d %s", rec.Code, rec.Body.String())
	}
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"ok":true`)) {
		t.Fatalf("expected ok response, got %s", rec.Body.String())
	}

	logs, err := db.ListRequestBinLogs(context.Background(), 10)
	if err != nil {
		t.Fatalf("list request bin logs: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected 1 log, got %d", len(logs))
	}
	if logs[0].Method != "POST" {
		t.Fatalf("expected POST, got %s", logs[0].Method)
	}
	if !strings.Contains(logs[0].Path, "/api/v1/bin/traccar/test") {
		t.Fatalf("expected path to contain bin path, got %s", logs[0].Path)
	}
	if logs[0].Query != "foo=bar" {
		t.Fatalf("expected query foo=bar, got %s", logs[0].Query)
	}
	if !strings.Contains(logs[0].Body, "hello") {
		t.Fatalf("expected body to contain hello, got %s", logs[0].Body)
	}

	// DELETE should also be captured.
	req = httptest.NewRequest(http.MethodDelete, "/api/v1/bin/anything", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for DELETE, got %d", rec.Code)
	}

	logs, err = db.ListRequestBinLogs(context.Background(), 10)
	if err != nil {
		t.Fatalf("list request bin logs: %v", err)
	}
	if len(logs) != 2 {
		t.Fatalf("expected 2 logs, got %d", len(logs))
	}

	// Admin can clear the bin.
	if err := db.DeleteRequestBinLogs(context.Background()); err != nil {
		t.Fatalf("delete request bin logs: %v", err)
	}
	logs, err = db.ListRequestBinLogs(context.Background(), 10)
	if err != nil {
		t.Fatalf("list request bin logs after delete: %v", err)
	}
	if len(logs) != 0 {
		t.Fatalf("expected 0 logs after delete, got %d", len(logs))
	}
}

func TestRequestBinDisabled(t *testing.T) {
	cfg := config.Defaults()
	cfg.DBPath = t.TempDir() + "/test.db"
	// RequestBinEnabled is false by default.

	db, err := store.New(context.Background(), cfg.DBPath)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	srv, err := NewServer(db, cfg)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/bin/foo", bytes.NewReader([]byte("{}")))
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when disabled, got %d", rec.Code)
	}
}

func TestCredentialEdit(t *testing.T) {
	_, srv := newTestServer(t)
	cookies, csrf := login(t, srv)

	person := createTestPerson(t, srv, cookies, csrf, "Alice", "#ff0000")

	body, _ := json.Marshal(map[string]any{"person_id": person.ID, "label": "phonoe", "provider": "owntracks", "device_id": "dev-a"})
	rec := authedRequest(t, srv, http.MethodPost, "/api/admin/credentials", body, cookies, csrf)
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Credential store.DeviceCredential `json:"credential"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	id := created.Credential.ID

	someone := createTestPerson(t, srv, cookies, csrf, "Bob", "#00ff00")
	body, _ = json.Marshal(map[string]any{"person_id": someone.ID, "label": "watch", "provider": "traccar", "device_id": "dev-b"})
	if rec := authedRequest(t, srv, http.MethodPost, "/api/admin/credentials", body, cookies, csrf); rec.Code != http.StatusOK {
		t.Fatalf("create second: %d", rec.Code)
	}

	// Edit label and device id.
	body, _ = json.Marshal(map[string]any{"label": "phone", "device_id": "dev-a2"})
	rec = authedRequest(t, srv, http.MethodPatch, "/api/admin/credentials/"+strconv.FormatInt(id, 10), body, cookies, csrf)
	if rec.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body.String())
	}
	var edited store.DeviceCredential
	if err := json.Unmarshal(rec.Body.Bytes(), &edited); err != nil {
		t.Fatal(err)
	}
	if edited.Label != "phone" || edited.DeviceID != "dev-a2" {
		t.Fatalf("unexpected after edit: %+v", edited)
	}

	// Device id collision -> 409.
	body, _ = json.Marshal(map[string]any{"label": "phone", "device_id": "dev-b"})
	rec = authedRequest(t, srv, http.MethodPatch, "/api/admin/credentials/"+strconv.FormatInt(id, 10), body, cookies, csrf)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on device id collision, got %d %s", rec.Code, rec.Body.String())
	}

	// Empty label -> 400.
	body, _ = json.Marshal(map[string]any{"label": "  ", "device_id": ""})
	rec = authedRequest(t, srv, http.MethodPatch, "/api/admin/credentials/"+strconv.FormatInt(id, 10), body, cookies, csrf)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty label, got %d", rec.Code)
	}

	// Unknown id -> 404.
	body, _ = json.Marshal(map[string]any{"label": "ghost", "device_id": ""})
	rec = authedRequest(t, srv, http.MethodPatch, "/api/admin/credentials/9999", body, cookies, csrf)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown credential, got %d", rec.Code)
	}

	// CSRF required.
	req := httptest.NewRequest(http.MethodPatch, "/api/admin/credentials/"+strconv.FormatInt(id, 10), bytes.NewReader([]byte(`{"label":"x","device_id":""}`)))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without csrf, got %d", rec.Code)
	}
}
