package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(context.Background(), t.TempDir()+"/test.db")
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestCreateAndGetPerson(t *testing.T) {
	s := newTestStore(t)
	p, err := s.CreatePerson(context.Background(), "Alice", "#ff0000")
	if err != nil {
		t.Fatalf("create person: %v", err)
	}
	if p.Name != "Alice" {
		t.Fatalf("expected Alice, got %s", p.Name)
	}

	got, err := s.GetPerson(context.Background(), p.ID)
	if err != nil {
		t.Fatalf("get person: %v", err)
	}
	if got.Name != "Alice" {
		t.Fatalf("expected Alice, got %s", got.Name)
	}
}

func TestListPeople(t *testing.T) {
	s := newTestStore(t)
	people, err := s.ListPeople(context.Background())
	if err != nil {
		t.Fatalf("list people: %v", err)
	}
	if len(people) != 0 {
		t.Fatalf("expected 0 people initially, got %d", len(people))
	}

	if _, err := s.CreatePerson(context.Background(), "Alice", "#ff0000"); err != nil {
		t.Fatalf("create person: %v", err)
	}
	if _, err := s.CreatePerson(context.Background(), "Bob", "#00ff00"); err != nil {
		t.Fatalf("create person: %v", err)
	}
	people, err = s.ListPeople(context.Background())
	if err != nil {
		t.Fatalf("list people: %v", err)
	}
	if len(people) != 2 {
		t.Fatalf("expected 2 people, got %d", len(people))
	}
}

func TestEmptyListJSON(t *testing.T) {
	s := newTestStore(t)
	people, _ := s.ListPeople(context.Background())
	creds, _ := s.ListDeviceCredentials(context.Background())
	admins, _ := s.ListAdmins(context.Background())
	locs, _ := s.LatestLocations(context.Background(), time.Hour, true)

	for _, v := range []any{people, creds, admins, locs} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if string(b) == "null" {
			t.Fatalf("expected empty array, got null for %T", v)
		}
	}
}

func TestLocationLifecycle(t *testing.T) {
	s := newTestStore(t)
	p, err := s.CreatePerson(context.Background(), "Alice", "#ff0000")
	if err != nil {
		t.Fatalf("create person: %v", err)
	}

	loc := &Location{
		PersonID:  p.ID,
		Latitude:  40.7128,
		Longitude: -74.006,
		Accuracy:  10,
		Altitude:  5,
		Battery:   80,
		Timestamp: time.Now().UTC(),
		Source:    "test",
	}
	if err := s.InsertLocation(context.Background(), loc); err != nil {
		t.Fatalf("insert location: %v", err)
	}

	latest, err := s.LatestLocations(context.Background(), time.Hour, true)
	if err != nil {
		t.Fatalf("latest locations: %v", err)
	}
	if len(latest) != 1 {
		t.Fatalf("expected 1 latest, got %d", len(latest))
	}
	if latest[0].Location == nil {
		t.Fatal("expected location")
	}
	if latest[0].Location.Latitude != 40.7128 {
		t.Fatalf("expected lat 40.7128, got %f", latest[0].Location.Latitude)
	}
}

func TestStaleTimeout(t *testing.T) {
	s := newTestStore(t)
	p, err := s.CreatePerson(context.Background(), "Alice", "#ff0000")
	if err != nil {
		t.Fatalf("create person: %v", err)
	}

	loc := &Location{
		PersonID:  p.ID,
		Latitude:  40.7128,
		Longitude: -74.006,
		Timestamp: time.Now().UTC().Add(-2 * time.Hour),
		Source:    "test",
	}
	if err := s.InsertLocation(context.Background(), loc); err != nil {
		t.Fatalf("insert location: %v", err)
	}

	latest, err := s.LatestLocations(context.Background(), time.Hour, true)
	if err != nil {
		t.Fatalf("latest locations: %v", err)
	}
	if len(latest) != 1 {
		t.Fatalf("expected 1 person, got %d", len(latest))
	}
	if latest[0].Location != nil {
		t.Fatal("expected stale location to be excluded")
	}
}

func TestMigrationsFromOldDB(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "legacy.db")

	// Create a legacy database without the credential_id column and without
	// schema_migrations tracking.
	legacyDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	if _, err := legacyDB.Exec(`
CREATE TABLE people (id INTEGER PRIMARY KEY, name TEXT, color TEXT, created_at DATETIME);
CREATE TABLE locations (id INTEGER PRIMARY KEY, person_id INTEGER, latitude REAL, longitude REAL, timestamp DATETIME, source TEXT, created_at DATETIME);
CREATE TABLE device_credentials (id INTEGER PRIMARY KEY, person_id INTEGER, label TEXT, token_hash TEXT, provider TEXT, created_at DATETIME);
CREATE TABLE admin_users (id INTEGER PRIMARY KEY, username TEXT, password_hash TEXT, created_at DATETIME);
PRAGMA user_version = 1;
`); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}
	legacyDB.Close()

	s, err := New(context.Background(), dbPath)
	if err != nil {
		t.Fatalf("open with migrations: %v", err)
	}
	defer s.Close()

	if _, err := s.db.Exec(`SELECT credential_id FROM locations`); err != nil {
		t.Fatalf("credential_id column missing after migration: %v", err)
	}

	var version int
	if err := s.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if version < 2 {
		t.Fatalf("expected schema_migrations version >= 2, got %d", version)
	}
}

func TestGetLocationsByPersonAndPruning(t *testing.T) {
	s := newTestStore(t)
	p, err := s.CreatePerson(context.Background(), "Alice", "#ff0000")
	if err != nil {
		t.Fatalf("create person: %v", err)
	}

	now := time.Now().UTC()
	old := &Location{
		PersonID:  p.ID,
		Latitude:  40.0,
		Longitude: -74.0,
		Timestamp: now.Add(-100 * 24 * time.Hour),
		Source:    "test",
	}
	recent := &Location{
		PersonID:  p.ID,
		Latitude:  41.0,
		Longitude: -75.0,
		Timestamp: now.Add(-1 * time.Hour),
		Source:    "test",
	}
	if err := s.InsertLocation(context.Background(), old); err != nil {
		t.Fatalf("insert old: %v", err)
	}
	if err := s.InsertLocation(context.Background(), recent); err != nil {
		t.Fatalf("insert recent: %v", err)
	}

	locs, err := s.GetLocationsByPerson(context.Background(), p.ID, now.Add(-24*time.Hour), now)
	if err != nil {
		t.Fatalf("get locations: %v", err)
	}
	if len(locs) != 1 {
		t.Fatalf("expected 1 recent location, got %d", len(locs))
	}

	pruned, err := s.DeleteLocationsBefore(context.Background(), now.Add(-30*24*time.Hour))
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if pruned != 1 {
		t.Fatalf("expected 1 pruned row, got %d", pruned)
	}

	locs, err = s.GetLocationsByPerson(context.Background(), p.ID, now.Add(-200*24*time.Hour), now)
	if err != nil {
		t.Fatalf("get locations after prune: %v", err)
	}
	if len(locs) != 1 {
		t.Fatalf("expected 1 location after prune, got %d", len(locs))
	}
}

func TestPersonHidden(t *testing.T) {
	s := newTestStore(t)
	p, err := s.CreatePerson(context.Background(), "Alice", "#ff0000")
	if err != nil {
		t.Fatalf("create person: %v", err)
	}

	loc := &Location{
		PersonID:  p.ID,
		Latitude:  40.0,
		Longitude: -74.0,
		Timestamp: time.Now().UTC(),
		Source:    "test",
	}
	if err := s.InsertLocation(context.Background(), loc); err != nil {
		t.Fatalf("insert location: %v", err)
	}

	visible, err := s.LatestLocations(context.Background(), time.Hour, false)
	if err != nil {
		t.Fatalf("latest visible: %v", err)
	}
	if len(visible) != 1 {
		t.Fatalf("expected 1 visible person, got %d", len(visible))
	}

	if err := s.SetPersonHidden(context.Background(), p.ID, true); err != nil {
		t.Fatalf("set hidden: %v", err)
	}

	visible, err = s.LatestLocations(context.Background(), time.Hour, false)
	if err != nil {
		t.Fatalf("latest visible after hide: %v", err)
	}
	if len(visible) != 0 {
		t.Fatalf("expected 0 visible people after hide, got %d", len(visible))
	}

	all, err := s.LatestLocations(context.Background(), time.Hour, true)
	if err != nil {
		t.Fatalf("latest all: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("expected 1 person when including hidden, got %d", len(all))
	}
}

func TestSetAdminPassword(t *testing.T) {
	s := newTestStore(t)

	if err := s.SetAdminPassword(context.Background(), "admin", "firstpassword"); err != nil {
		t.Fatalf("set admin password: %v", err)
	}

	admin, err := s.GetAdmin(context.Background(), "admin")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	if admin.PasswordHash == "" {
		t.Fatal("expected password hash to be set")
	}
	if !CheckPassword("firstpassword", admin.PasswordHash) {
		t.Fatal("expected password to match")
	}

	if err := s.SetAdminPassword(context.Background(), "admin", "secondpassword"); err != nil {
		t.Fatalf("update admin password: %v", err)
	}

	admin, err = s.GetAdmin(context.Background(), "admin")
	if err != nil {
		t.Fatalf("get admin after update: %v", err)
	}
	if !CheckPassword("secondpassword", admin.PasswordHash) {
		t.Fatal("expected updated password to match")
	}
}

func TestCredentialTracking(t *testing.T) {
	s := newTestStore(t)
	p, err := s.CreatePerson(context.Background(), "Alice", "#ff0000")
	if err != nil {
		t.Fatalf("create person: %v", err)
	}
	token, cred, err := s.CreateDeviceCredential(context.Background(), p.ID, "phone", "", "owntracks", "", false)
	if err != nil {
		t.Fatalf("create credential: %v", err)
	}
	_ = token

	loc := &Location{
		PersonID:     p.ID,
		CredentialID: cred.ID,
		Latitude:     40.7128,
		Longitude:    -74.006,
		Timestamp:    time.Now().UTC(),
		Source:       "owntracks",
	}
	if err := s.InsertLocation(context.Background(), loc); err != nil {
		t.Fatalf("insert location: %v", err)
	}

	latest, err := s.LatestLocationsByCredential(context.Background(), time.Hour)
	if err != nil {
		t.Fatalf("latest by credential: %v", err)
	}
	if len(latest) != 1 {
		t.Fatalf("expected 1 credential, got %d", len(latest))
	}
	if latest[0].Location == nil {
		t.Fatal("expected location")
	}
	if latest[0].Location.CredentialID != cred.ID {
		t.Fatalf("expected credential id %d, got %d", cred.ID, latest[0].Location.CredentialID)
	}
}

func TestDeviceCredential(t *testing.T) {
	s := newTestStore(t)
	p, err := s.CreatePerson(context.Background(), "Alice", "#ff0000")
	if err != nil {
		t.Fatalf("create person: %v", err)
	}

	token, cred, err := s.CreateDeviceCredential(context.Background(), p.ID, "phone", "alice", "owntracks", "", false)
	if err != nil {
		t.Fatalf("create credential: %v", err)
	}
	if cred.Label != "phone" {
		t.Fatalf("expected label phone, got %s", cred.Label)
	}

	found, err := s.FindDeviceCredentialByToken(context.Background(), token)
	if err != nil {
		t.Fatalf("find credential: %v", err)
	}
	if found.PersonID != p.ID {
		t.Fatalf("expected person id %d, got %d", p.ID, found.PersonID)
	}

	if err := s.TouchDeviceCredential(context.Background(), cred.ID); err != nil {
		t.Fatalf("touch credential: %v", err)
	}
	found, err = s.FindDeviceCredentialByToken(context.Background(), token)
	if err != nil {
		t.Fatalf("find credential after touch: %v", err)
	}
	if found.LastUsed == nil {
		t.Fatal("expected last_used to be set")
	}

	if err := s.DeleteDeviceCredential(context.Background(), cred.ID); err != nil {
		t.Fatalf("delete credential: %v", err)
	}
	if _, err := s.FindDeviceCredentialByToken(context.Background(), token); err == nil {
		t.Fatal("expected credential to be deleted")
	}
}

func TestAdminLifecycle(t *testing.T) {
	s := newTestStore(t)
	if err := s.CreateAdmin(context.Background(), "admin", "unit-test-password"); err != nil {
		t.Fatalf("create admin: %v", err)
	}

	admins, err := s.ListAdmins(context.Background())
	if err != nil {
		t.Fatalf("list admins: %v", err)
	}
	if len(admins) != 1 || admins[0].Username != "admin" {
		t.Fatalf("expected admin user, got %+v", admins)
	}

	admin, err := s.GetAdmin(context.Background(), "admin")
	if err != nil {
		t.Fatalf("get admin: %v", err)
	}
	if !CheckPassword("unit-test-password", admin.PasswordHash) {
		t.Fatal("password verification failed")
	}
	if CheckPassword("wrong", admin.PasswordHash) {
		t.Fatal("password verification should have failed")
	}
}

func TestUpdateDeviceCredential(t *testing.T) {
	s := newTestStore(t)
	p, err := s.CreatePerson(context.Background(), "Alice", "#ff0000")
	if err != nil {
		t.Fatalf("create person: %v", err)
	}
	_, c1, err := s.CreateDeviceCredential(context.Background(), p.ID, "phonoe", "", "owntracks", "dev-1", false)
	if err != nil {
		t.Fatalf("create credential: %v", err)
	}
	_, c2, err := s.CreateDeviceCredential(context.Background(), p.ID, "watch", "", "traccar", "dev-2", false)
	if err != nil {
		t.Fatalf("create second credential: %v", err)
	}

	// Fix the label typo and device id.
	if err := s.UpdateDeviceCredential(context.Background(), c1.ID, "phone", "dev-1b"); err != nil {
		t.Fatalf("update credential: %v", err)
	}
	got, err := s.GetDeviceCredential(context.Background(), c1.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Label != "phone" || got.DeviceID != "dev-1b" {
		t.Fatalf("unexpected after update: %+v", got)
	}

	// Device id collision surfaces as ErrDeviceIDTaken.
	if err := s.UpdateDeviceCredential(context.Background(), c1.ID, "phone", "dev-2"); !errors.Is(err, ErrDeviceIDTaken) {
		t.Fatalf("expected ErrDeviceIDTaken, got %v", err)
	}

	// Clearing the device id stores NULL and multiple NULLs are allowed.
	if err := s.UpdateDeviceCredential(context.Background(), c1.ID, "phone", ""); err != nil {
		t.Fatalf("clear device id: %v", err)
	}
	if err := s.UpdateDeviceCredential(context.Background(), c2.ID, "watch", ""); err != nil {
		t.Fatalf("clear second device id: %v", err)
	}
	got, _ = s.GetDeviceCredential(context.Background(), c1.ID)
	if got.DeviceID != "" {
		t.Fatalf("expected empty device id, got %q", got.DeviceID)
	}
}

func TestSessionLifecycle(t *testing.T) {
	s := newTestStore(t)
	if err := s.CreateAdmin(context.Background(), "admin", "unit-test-password"); err != nil {
		t.Fatalf("create admin: %v", err)
	}

	sess, err := s.CreateSession(context.Background(), "admin", time.Hour)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	got, err := s.GetSession(context.Background(), sess.Token)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	if got.Username != "admin" {
		t.Fatalf("expected admin, got %s", got.Username)
	}

	if err := s.DeleteSession(context.Background(), sess.Token); err != nil {
		t.Fatalf("delete session: %v", err)
	}
	if _, err := s.GetSession(context.Background(), sess.Token); err == nil {
		t.Fatal("expected session to be deleted")
	}
}

func TestHashToken(t *testing.T) {
	if hashToken("foo") != hashToken("foo") {
		t.Fatal("hashToken should be deterministic")
	}
	if hashToken("foo") == hashToken("bar") {
		t.Fatal("hashToken should produce different outputs")
	}
}

func TestTestCredentialAndLogs(t *testing.T) {
	s := newTestStore(t)
	p, err := s.CreatePerson(context.Background(), "Alice", "#ff0000")
	if err != nil {
		t.Fatalf("create person: %v", err)
	}

	token, cred, err := s.CreateDeviceCredential(context.Background(), p.ID, "debug", "", "owntracks", "", true)
	if err != nil {
		t.Fatalf("create test credential: %v", err)
	}
	if !cred.IsTest {
		t.Fatal("expected credential to be a test credential")
	}

	found, err := s.FindDeviceCredentialByToken(context.Background(), token)
	if err != nil {
		t.Fatalf("find credential: %v", err)
	}
	if !found.IsTest {
		t.Fatal("expected found credential to be a test credential")
	}

	if err := s.InsertTestLog(context.Background(), &TestLog{
		CredentialID:   cred.ID,
		Method:         "POST",
		Path:           "/api/v1/owntracks",
		Query:          "",
		Headers:        `{"Content-Type":["application/json"]}`,
		Body:           `{"_type":"location","lat":1,"lon":2}`,
		ResponseStatus: 204,
		RemoteAddr:     "192.0.2.1",
	}); err != nil {
		t.Fatalf("insert test log: %v", err)
	}

	logs, err := s.ListTestLogsByCredential(context.Background(), cred.ID, 10)
	if err != nil {
		t.Fatalf("list test logs: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("expected 1 test log, got %d", len(logs))
	}
	if logs[0].Method != "POST" {
		t.Fatalf("expected POST, got %s", logs[0].Method)
	}
}
