package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

// Store provides persistence for locations, people, credentials, and admins.
type Store struct {
	db *sql.DB
}

// New opens the SQLite database and runs migrations.
func New(ctx context.Context, path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)

	if err := db.PingContext(ctx); err != nil {
		return nil, err
	}

	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// Ping verifies the database connection is alive.
func (s *Store) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// CreatePerson adds a new person.
func (s *Store) CreatePerson(ctx context.Context, name, color string) (*Person, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO people (name, color) VALUES (?, ?)`, name, color)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetPerson(ctx, id)
}

// GetPerson fetches a person by ID.
func (s *Store) GetPerson(ctx context.Context, id int64) (*Person, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, name, color, hidden, created_at FROM people WHERE id = ?`, id)
	p := &Person{}
	if err := row.Scan(&p.ID, &p.Name, &p.Color, &p.Hidden, &p.CreatedAt); err != nil {
		return nil, err
	}
	return p, nil
}

// ListPeople returns all people.
func (s *Store) ListPeople(ctx context.Context) ([]Person, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, color, hidden, created_at FROM people ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	people := make([]Person, 0)
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.ID, &p.Name, &p.Color, &p.Hidden, &p.CreatedAt); err != nil {
			return nil, err
		}
		people = append(people, p)
	}
	return people, rows.Err()
}

// SetPersonHidden toggles whether a person is shown on the public map.
func (s *Store) SetPersonHidden(ctx context.Context, id int64, hidden bool) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE people SET hidden = ? WHERE id = ?`, hidden, id)
	return err
}

// DeletePerson removes a person and related data.
func (s *Store) DeletePerson(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM people WHERE id = ?`, id)
	return err
}

// InsertLocation records a location report.
func (s *Store) InsertLocation(ctx context.Context, loc *Location) error {
	if loc.Timestamp.IsZero() {
		loc.Timestamp = time.Now().UTC()
	}
	var credID interface{}
	if loc.CredentialID > 0 {
		credID = loc.CredentialID
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO locations (person_id, credential_id, latitude, longitude, accuracy, altitude, battery, timestamp, source)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		loc.PersonID, credID, loc.Latitude, loc.Longitude, loc.Accuracy, loc.Altitude, loc.Battery,
		loc.Timestamp.UTC(), loc.Source)
	return err
}

// LatestLocations returns the most recent non-stale location for each person.
// Locations older than staleThreshold are ignored. Hidden people are excluded
// unless includeHidden is true.
func (s *Store) LatestLocations(ctx context.Context, staleThreshold time.Duration, includeHidden bool) ([]PersonLocation, error) {
	cutoff := time.Now().UTC().Add(-staleThreshold)
	hiddenFilter := ""
	if !includeHidden {
		hiddenFilter = "WHERE p.hidden = 0"
	}
	query := `
SELECT p.id, p.name, p.color, p.hidden, p.created_at,
       l.id, l.credential_id, l.latitude, l.longitude, l.accuracy, l.altitude, l.battery, l.timestamp, l.source
FROM people p
LEFT JOIN (
    SELECT person_id, MAX(timestamp) AS max_ts
    FROM locations
    WHERE timestamp >= ?
    GROUP BY person_id
) latest ON p.id = latest.person_id
LEFT JOIN locations l ON l.person_id = latest.person_id AND l.timestamp = latest.max_ts
` + hiddenFilter + `
ORDER BY p.name`

	rows, err := s.db.QueryContext(ctx, query, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	results := make([]PersonLocation, 0)
	for rows.Next() {
		var pl PersonLocation
		var hidden int
		var locID, credID sql.NullInt64
		var lat, lon, acc, alt sql.NullFloat64
		var batt sql.NullInt64
		var ts sql.NullTime
		var src sql.NullString

		err := rows.Scan(
			&pl.ID, &pl.Name, &pl.Color, &hidden, &pl.CreatedAt,
			&locID, &credID, &lat, &lon, &acc, &alt, &batt, &ts, &src,
		)
		if err != nil {
			return nil, err
		}
		pl.Hidden = hidden != 0
		if locID.Valid {
			pl.Location = &Location{
				ID:           locID.Int64,
				PersonID:     pl.ID,
				CredentialID: credID.Int64,
				Latitude:     lat.Float64,
				Longitude:    lon.Float64,
				Accuracy:     acc.Float64,
				Altitude:     alt.Float64,
				Battery:      int(batt.Int64),
				Timestamp:    ts.Time.UTC(),
				Source:       src.String,
			}
		}
		results = append(results, pl)
	}
	return results, rows.Err()
}

const maxHistoryRows = 1000

// GetLocationsByPerson returns location reports for a person within a time range.
// Results are ordered oldest to newest and capped to prevent huge responses.
func (s *Store) GetLocationsByPerson(ctx context.Context, personID int64, from, to time.Time) ([]Location, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, credential_id, latitude, longitude, accuracy, altitude, battery, timestamp, source
		 FROM locations
		 WHERE person_id = ? AND timestamp >= ? AND timestamp <= ?
		 ORDER BY timestamp ASC
		 LIMIT ?`,
		personID, from.UTC(), to.UTC(), maxHistoryRows)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []Location
	for rows.Next() {
		var loc Location
		var credID sql.NullInt64
		if err := rows.Scan(&loc.ID, &credID, &loc.Latitude, &loc.Longitude, &loc.Accuracy, &loc.Altitude, &loc.Battery, &loc.Timestamp, &loc.Source); err != nil {
			return nil, err
		}
		loc.PersonID = personID
		loc.CredentialID = credID.Int64
		results = append(results, loc)
	}
	return results, rows.Err()
}

// DeleteLocationsBefore removes all location reports older than the cutoff.
func (s *Store) DeleteLocationsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM locations WHERE timestamp < ?`, cutoff.UTC())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// LatestLocationsByCredential returns the most recent non-stale location for each credential.
func (s *Store) LatestLocationsByCredential(ctx context.Context, staleThreshold time.Duration) ([]PersonLocation, error) {
	cutoff := time.Now().UTC().Add(-staleThreshold)
	query := `
SELECT p.id, p.name, p.color, p.hidden, p.created_at,
       l.id, l.credential_id, l.latitude, l.longitude, l.accuracy, l.altitude, l.battery, l.timestamp, l.source
FROM device_credentials c
JOIN people p ON p.id = c.person_id
LEFT JOIN (
    SELECT credential_id, MAX(timestamp) AS max_ts
    FROM locations
    WHERE timestamp >= ?
    GROUP BY credential_id
) latest ON c.id = latest.credential_id
LEFT JOIN locations l ON l.credential_id = latest.credential_id AND l.timestamp = latest.max_ts
ORDER BY p.name, c.label`

	rows, err := s.db.QueryContext(ctx, query, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []PersonLocation
	for rows.Next() {
		var pl PersonLocation
		var hidden int
		var locID, credID sql.NullInt64
		var lat, lon, acc, alt sql.NullFloat64
		var batt sql.NullInt64
		var ts sql.NullTime
		var src sql.NullString

		if err := rows.Scan(
			&pl.ID, &pl.Name, &pl.Color, &hidden, &pl.CreatedAt,
			&locID, &credID, &lat, &lon, &acc, &alt, &batt, &ts, &src,
		); err != nil {
			return nil, err
		}
		pl.Hidden = hidden != 0
		if locID.Valid {
			pl.Location = &Location{
				ID:           locID.Int64,
				PersonID:     pl.ID,
				CredentialID: credID.Int64,
				Latitude:     lat.Float64,
				Longitude:    lon.Float64,
				Accuracy:     acc.Float64,
				Altitude:     alt.Float64,
				Battery:      int(batt.Int64),
				Timestamp:    ts.Time.UTC(),
				Source:       src.String,
			}
		}
		results = append(results, pl)
	}
	return results, rows.Err()
}

// CreateDeviceCredential creates an API token for a person/integration.
func (s *Store) CreateDeviceCredential(ctx context.Context, personID int64, label, username, provider, deviceID string, isTest bool) (string, *DeviceCredential, error) {
	token := "wf_" + uuid.Must(uuid.NewRandom()).String()
	hash := hashToken(token)
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO device_credentials (person_id, label, username, token_hash, provider, device_id, is_test)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		personID, label, nullIfEmpty(username), hash, provider, nullIfEmpty(deviceID), boolToInt(isTest))
	if err != nil {
		return "", nil, err
	}
	id, _ := res.LastInsertId()
	cred, err := s.GetDeviceCredential(ctx, id)
	return token, cred, err
}

// GetDeviceCredential fetches a credential by ID.
func (s *Store) GetDeviceCredential(ctx context.Context, id int64) (*DeviceCredential, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, person_id, label, username, provider, device_id, is_test, last_used, created_at
		 FROM device_credentials WHERE id = ?`, id)
	c := &DeviceCredential{}
	var u, did sql.NullString
	var isTest int
	var lastUsed sql.NullTime
	if err := row.Scan(&c.ID, &c.PersonID, &c.Label, &u, &c.Provider, &did, &isTest, &lastUsed, &c.CreatedAt); err != nil {
		return nil, err
	}
	c.Username = u.String
	c.DeviceID = did.String
	c.IsTest = isTest != 0
	if lastUsed.Valid {
		t := lastUsed.Time
		c.LastUsed = &t
	}
	return c, nil
}

// ListDeviceCredentials returns all credentials.
func (s *Store) ListDeviceCredentials(ctx context.Context) ([]DeviceCredential, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, person_id, label, username, provider, device_id, is_test, last_used, created_at
		 FROM device_credentials ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	creds := make([]DeviceCredential, 0)
	for rows.Next() {
		var c DeviceCredential
		var u, did sql.NullString
		var isTest int
		var lastUsed sql.NullTime
		if err := rows.Scan(&c.ID, &c.PersonID, &c.Label, &u, &c.Provider, &did, &isTest, &lastUsed, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.Username = u.String
		c.DeviceID = did.String
		c.IsTest = isTest != 0
		if lastUsed.Valid {
			t := lastUsed.Time
			c.LastUsed = &t
		}
		creds = append(creds, c)
	}
	return creds, rows.Err()
}

// FindDeviceCredentialByToken validates a raw token and returns the credential.
func (s *Store) FindDeviceCredentialByToken(ctx context.Context, rawToken string) (*DeviceCredential, error) {
	if rawToken == "" {
		return nil, errors.New("missing token")
	}
	hash := hashToken(rawToken)
	row := s.db.QueryRowContext(ctx,
		`SELECT id, person_id, label, username, provider, device_id, is_test, last_used, created_at
		 FROM device_credentials WHERE token_hash = ?`, hash)
	c := &DeviceCredential{}
	var u, did sql.NullString
	var isTest int
	var lastUsed sql.NullTime
	if err := row.Scan(&c.ID, &c.PersonID, &c.Label, &u, &c.Provider, &did, &isTest, &lastUsed, &c.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("invalid token")
		}
		return nil, err
	}
	c.Username = u.String
	c.DeviceID = did.String
	c.IsTest = isTest != 0
	if lastUsed.Valid {
		t := lastUsed.Time
		c.LastUsed = &t
	}
	return c, nil
}

// FindDeviceCredentialByDeviceID looks up a credential by its client-supplied device id.
func (s *Store) FindDeviceCredentialByDeviceID(ctx context.Context, deviceID string) (*DeviceCredential, error) {
	if deviceID == "" {
		return nil, errors.New("missing device id")
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT id, person_id, label, username, provider, device_id, is_test, last_used, created_at
		 FROM device_credentials WHERE device_id = ?`, deviceID)
	c := &DeviceCredential{}
	var u, did sql.NullString
	var isTest int
	var lastUsed sql.NullTime
	if err := row.Scan(&c.ID, &c.PersonID, &c.Label, &u, &c.Provider, &did, &isTest, &lastUsed, &c.CreatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("invalid device id")
		}
		return nil, err
	}
	c.Username = u.String
	c.DeviceID = did.String
	c.IsTest = isTest != 0
	if lastUsed.Valid {
		t := lastUsed.Time
		c.LastUsed = &t
	}
	return c, nil
}

// TouchDeviceCredential updates the last_used timestamp.
func (s *Store) TouchDeviceCredential(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE device_credentials SET last_used = ? WHERE id = ?`,
		time.Now().UTC(), id)
	return err
}

// ErrDeviceIDTaken is returned when a credential's device_id collides with
// another credential's.
var ErrDeviceIDTaken = errors.New("device id already in use")

// UpdateDeviceCredential edits the mutable fields of a credential (label and
// device id). The token hash and person assignment are intentionally not
// editable here.
func (s *Store) UpdateDeviceCredential(ctx context.Context, id int64, label, deviceID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE device_credentials SET label = ?, device_id = ? WHERE id = ?`,
		label, nullIfEmpty(deviceID), id)
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed: device_credentials.device_id") {
		return ErrDeviceIDTaken
	}
	return err
}

// DeleteDeviceCredential removes a credential.
func (s *Store) DeleteDeviceCredential(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM device_credentials WHERE id = ?`, id)
	return err
}

// InsertTestLog records a raw request captured by a test credential.
func (s *Store) InsertTestLog(ctx context.Context, log *TestLog) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO device_test_logs (credential_id, method, path, query, headers, body, response_status, remote_addr)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		log.CredentialID, log.Method, log.Path, log.Query, log.Headers, log.Body, log.ResponseStatus, log.RemoteAddr)
	return err
}

// ListTestLogsByCredential returns recent test logs for a credential, newest first.
func (s *Store) ListTestLogsByCredential(ctx context.Context, credentialID int64, limit int) ([]TestLog, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, credential_id, method, path, query, headers, body, response_status, remote_addr, created_at
		 FROM device_test_logs
		 WHERE credential_id = ?
		 ORDER BY created_at DESC
		 LIMIT ?`,
		credentialID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	logs := make([]TestLog, 0)
	for rows.Next() {
		var l TestLog
		if err := rows.Scan(&l.ID, &l.CredentialID, &l.Method, &l.Path, &l.Query, &l.Headers, &l.Body, &l.ResponseStatus, &l.RemoteAddr, &l.CreatedAt); err != nil {
			return nil, err
		}
		logs = append(logs, l)
	}
	return logs, rows.Err()
}

// CreateAdmin creates an admin user with a hashed password.
func (s *Store) CreateAdmin(ctx context.Context, username, password string) error {
	return s.SetAdminPassword(ctx, username, password)
}

// SetAdminPassword hashes and stores a password for an admin user, creating the
// user if it does not already exist.
func (s *Store) SetAdminPassword(ctx context.Context, username, password string) error {
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO admin_users (username, password_hash) VALUES (?, ?)
		 ON CONFLICT(username) DO UPDATE SET password_hash = excluded.password_hash`,
		username, hash)
	return err
}

// ListAdmins returns all admin usernames (without password hashes).
func (s *Store) ListAdmins(ctx context.Context) ([]AdminUser, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, username, created_at FROM admin_users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	admins := make([]AdminUser, 0)
	for rows.Next() {
		var a AdminUser
		if err := rows.Scan(&a.ID, &a.Username, &a.CreatedAt); err != nil {
			return nil, err
		}
		admins = append(admins, a)
	}
	return admins, rows.Err()
}

// GetAdminByID fetches an admin by ID.
func (s *Store) GetAdminByID(ctx context.Context, id int64) (*AdminUser, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, username, password_hash, created_at FROM admin_users WHERE id = ?`, id)
	a := &AdminUser{}
	if err := row.Scan(&a.ID, &a.Username, &a.PasswordHash, &a.CreatedAt); err != nil {
		return nil, err
	}
	return a, nil
}

// DeleteAdmin removes an admin user by ID, refusing to delete the last admin.
func (s *Store) DeleteAdmin(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM admin_users`).Scan(&count); err != nil {
		return err
	}
	if count <= 1 {
		return errors.New("cannot delete the last admin")
	}

	_, err = tx.ExecContext(ctx, `DELETE FROM admin_users WHERE id = ?`, id)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// GetAdmin fetches an admin by username.
func (s *Store) GetAdmin(ctx context.Context, username string) (*AdminUser, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, username, password_hash, created_at FROM admin_users WHERE username = ?`, username)
	a := &AdminUser{}
	if err := row.Scan(&a.ID, &a.Username, &a.PasswordHash, &a.CreatedAt); err != nil {
		return nil, err
	}
	return a, nil
}

func nullIfEmpty(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// CreateSession stores a new admin session token.
func (s *Store) CreateSession(ctx context.Context, username string, lifetime time.Duration) (*Session, error) {
	token := uuid.Must(uuid.NewRandom()).String()
	expires := time.Now().UTC().Add(lifetime)
	csrfToken, err := GenerateToken(32)
	if err != nil {
		return nil, fmt.Errorf("generate csrf token: %w", err)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sessions (token, username, csrf_token, expires_at) VALUES (?, ?, ?, ?)`,
		token, username, csrfToken, expires)
	if err != nil {
		return nil, err
	}
	return &Session{Token: token, Username: username, CSRFToken: csrfToken, ExpiresAt: expires}, nil
}

// GetSession validates and returns a session.
func (s *Store) GetSession(ctx context.Context, token string) (*Session, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT token, username, csrf_token, expires_at FROM sessions WHERE token = ? AND expires_at > ?`,
		token, time.Now().UTC())
	sess := &Session{}
	if err := row.Scan(&sess.Token, &sess.Username, &sess.CSRFToken, &sess.ExpiresAt); err != nil {
		return nil, err
	}
	return sess, nil
}

// DeleteSession removes a session.
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM sessions WHERE token = ?`, token)
	return err
}

// PurgeExpiredSessions deletes old sessions.
func (s *Store) PurgeExpiredSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM sessions WHERE expires_at <= ?`, time.Now().UTC())
	return err
}

// InsertRequestBinLog records a raw request to the request bin.
func (s *Store) InsertRequestBinLog(ctx context.Context, log *RequestBinLog) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO request_bin_logs (method, path, query, headers, body, remote_addr)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		log.Method, log.Path, log.Query, log.Headers, log.Body, log.RemoteAddr)
	return err
}

// ListRequestBinLogs returns recent request bin logs, newest first.
func (s *Store) ListRequestBinLogs(ctx context.Context, limit int) ([]RequestBinLog, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, method, path, query, headers, body, remote_addr, created_at
		 FROM request_bin_logs
		 ORDER BY created_at DESC
		 LIMIT ?`,
		limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	logs := make([]RequestBinLog, 0)
	for rows.Next() {
		var l RequestBinLog
		if err := rows.Scan(&l.ID, &l.Method, &l.Path, &l.Query, &l.Headers, &l.Body, &l.RemoteAddr, &l.CreatedAt); err != nil {
			return nil, err
		}
		logs = append(logs, l)
	}
	return logs, rows.Err()
}

// DeleteRequestBinLogs clears all request bin logs.
func (s *Store) DeleteRequestBinLogs(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM request_bin_logs`)
	return err
}
