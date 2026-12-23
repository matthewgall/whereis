package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"whereis.gall.family/internal/config"
	"whereis.gall.family/internal/store"
)

func newHAServer(t *testing.T, haToken string) (*store.Store, http.Handler) {
	t.Helper()
	cfg := config.Defaults()
	cfg.DBPath = t.TempDir() + "/test.db"
	cfg.SessionSecret = "unit-test-session-secret"
	cfg.SiteTitle = "Where Is"
	cfg.StaleTimeout = 30 * time.Minute
	// Enable obfuscation to prove the HA endpoint is not affected by it.
	cfg.ObfuscatePublicLocations = true
	cfg.PublicLocationPrecision = 3
	cfg.HAReadToken = haToken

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

func seedHAData(t *testing.T, db *store.Store) {
	t.Helper()
	alice, err := db.CreatePerson(context.Background(), "Alice Smith", "#ff0000")
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	if err := db.InsertLocation(context.Background(), &store.Location{
		PersonID:  alice.ID,
		Latitude:  47.123456789,
		Longitude: -122.987654321,
		Accuracy:  12.5,
		Altitude:  42,
		Battery:   77,
		Timestamp: time.Now().UTC(),
		Source:    "owntracks",
	}); err != nil {
		t.Fatalf("insert alice location: %v", err)
	}

	bob, err := db.CreatePerson(context.Background(), "Bob", "#00ff00")
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	if err := db.SetPersonHidden(context.Background(), bob.ID, true); err != nil {
		t.Fatalf("hide bob: %v", err)
	}
	if err := db.InsertLocation(context.Background(), &store.Location{
		PersonID:  bob.ID,
		Latitude:  34.0,
		Longitude: -118.0,
		Timestamp: time.Now().UTC(),
		Source:    "traccar",
	}); err != nil {
		t.Fatalf("insert bob location: %v", err)
	}
}

type haResponse struct {
	Updated string `json:"updated"`
	Count   int    `json:"count"`
	People  []struct {
		ID          int64   `json:"id"`
		Name        string  `json:"name"`
		Slug        string  `json:"slug"`
		HasLocation bool    `json:"has_location"`
		Latitude    float64 `json:"latitude"`
		Longitude   float64 `json:"longitude"`
		Battery     int     `json:"battery"`
		Source      string  `json:"source"`
	} `json:"people"`
}

func TestHAEndpointTokenAuth(t *testing.T) {
	const token = "unit-test-ha-token"
	db, srv := newHAServer(t, token)
	seedHAData(t, db)

	get := func(auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/ha/people", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Correct token: 200 + full precision + includes hidden Bob.
	rec := get("Bearer " + token)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got %d %s", rec.Code, rec.Body.String())
	}
	var body haResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Count != 2 || len(body.People) != 2 {
		t.Fatalf("expected 2 people (incl. hidden), got %d/%d", body.Count, len(body.People))
	}
	if body.Updated == "" {
		t.Fatal("expected updated timestamp")
	}

	var alice, bob bool
	for _, p := range body.People {
		switch p.Name {
		case "Alice Smith":
			alice = true
			if p.Slug != "alice_smith" {
				t.Fatalf("expected slug alice_smith, got %q", p.Slug)
			}
			if !p.HasLocation {
				t.Fatal("expected Alice to have a location")
			}
			// Full precision must survive despite obfuscation being enabled.
			if p.Latitude != 47.123456789 || p.Longitude != -122.987654321 {
				t.Fatalf("expected full-precision coords, got %f,%f", p.Latitude, p.Longitude)
			}
			if p.Battery != 77 || p.Source != "owntracks" {
				t.Fatalf("unexpected attrs battery=%d source=%s", p.Battery, p.Source)
			}
		case "Bob":
			bob = true
			if p.Slug != "bob" {
				t.Fatalf("expected slug bob, got %q", p.Slug)
			}
			if p.Latitude != 34.0 {
				t.Fatalf("expected hidden Bob present with lat 34, got %f", p.Latitude)
			}
		}
	}
	if !alice || !bob {
		t.Fatalf("expected both Alice and Bob in payload (got alice=%v bob=%v)", alice, bob)
	}

	// Wrong token: 401.
	if rec := get("Bearer nope"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", rec.Code)
	}
	// No token, no session: 401.
	if rec := get(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", rec.Code)
	}
}

func TestHAEndpointAdminSessionWhenTokenUnset(t *testing.T) {
	// No token configured: endpoint locked off to bearer tokens, admin session works.
	db, srv := newHAServer(t, "")
	seedHAData(t, db)

	req := httptest.NewRequest(http.MethodGet, "/api/ha/people", nil)
	req.Header.Set("Authorization", "Bearer whatever")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with random token when HAReadToken unset, got %d", rec.Code)
	}

	cookies, _ := login(t, srv)
	req = httptest.NewRequest(http.MethodGet, "/api/ha/people", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with admin session, got %d %s", rec.Code, rec.Body.String())
	}
}
