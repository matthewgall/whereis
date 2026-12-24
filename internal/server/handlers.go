package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"whereis.gall.family/internal/store"
	"whereis.gall.family/internal/update"
)

// renderPage executes a page template using the shared _layout template.
// Each page file defines "head" and "content" blocks in its own isolated template set.
func (s *Server) renderPage(w http.ResponseWriter, r *http.Request, page, title string, data map[string]any) {
	if data == nil {
		data = make(map[string]any)
	}
	data["Layout"] = map[string]any{
		"Title": title,
	}
	data["SiteTitle"] = s.cfg.SiteTitle
	s.render(w, r, page, data)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	includeHidden := s.isAdmin(r)
	locations, err := s.store.LatestLocations(r.Context(), s.cfg.StaleTimeout, includeHidden)
	if err != nil {
		s.logger.Error("failed to load latest locations", "error", err)
	}
	for i := range locations {
		s.obfuscateLocation(&locations[i])
	}
	hasLocations := false
	for _, pl := range locations {
		if pl.Location != nil {
			hasLocations = true
			break
		}
	}
	title := s.cfg.SiteTitle
	if title == "" {
		title = "Where Is"
	}
	s.renderPage(w, r, "index.html", title, map[string]any{
		"HasLocations": hasLocations,
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	status := "ok"
	code := http.StatusOK
	if err := s.store.Ping(r.Context()); err != nil {
		status = "db error: " + err.Error()
		code = http.StatusServiceUnavailable
	}
	s.jsonStatus(w, code, map[string]any{"status": status})
}

func (s *Server) handleAPILocations(w http.ResponseWriter, r *http.Request) {
	includeHidden := s.isAdmin(r)
	locations, err := s.store.LatestLocations(r.Context(), s.cfg.StaleTimeout, includeHidden)
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	for i := range locations {
		s.obfuscateLocation(&locations[i])
	}
	s.json(w, locations)
}

func (s *Server) handleAPIPerCredentialLocations(w http.ResponseWriter, r *http.Request) {
	locations, err := s.store.LatestLocationsByCredential(r.Context(), s.cfg.StaleTimeout)
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.json(w, locations)
}

func (s *Server) handleAPIPersonHistory(w http.ResponseWriter, r *http.Request) {
	idStr := r.PathValue("id")
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		s.jsonError(w, fmt.Errorf("invalid person id"), http.StatusBadRequest)
		return
	}

	now := time.Now().UTC()
	from := now.Add(-24 * time.Hour)
	to := now
	if v := r.URL.Query().Get("from"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			from = t.UTC()
		}
	}
	if v := r.URL.Query().Get("to"); v != "" {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			to = t.UTC()
		}
	}

	if from.After(to) {
		s.jsonError(w, errors.New("invalid time range: from must be before to"), http.StatusBadRequest)
		return
	}

	// Clamp the requested range to the retention window to prevent scanning
	// data that has been pruned.
	retentionCutoff := now.Add(-s.cfg.LocationHistoryRetention)
	if from.Before(retentionCutoff) {
		from = retentionCutoff
	}

	locations, err := s.store.GetLocationsByPerson(r.Context(), id, from, to)
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.json(w, locations)
}

func (s *Server) insertAndBroadcast(ctx context.Context, loc *store.Location) error {
	if err := s.store.InsertLocation(ctx, loc); err != nil {
		return err
	}
	person, err := s.store.GetPerson(ctx, loc.PersonID)
	if err != nil {
		return err
	}
	// Broadcast the latest per-person view, applying stale timeout,
	// hidden-person filtering, and public-location obfuscation.
	latest, err := s.store.LatestLocations(ctx, s.cfg.StaleTimeout, false)
	if err != nil {
		return err
	}
	for i := range latest {
		s.obfuscateLocation(&latest[i])
		if latest[i].ID == loc.PersonID {
			s.broadcaster.Broadcast(&latest[i])
			return nil
		}
	}
	// If the new location is stale according to policy, still broadcast it
	// so the client can remove the marker if needed.
	s.broadcaster.Broadcast(&store.PersonLocation{Person: *person, Location: nil})
	return nil
}

// handleOwnTracks accepts OwnTracks HTTP JSON reports.
func (s *Server) handleOwnTracks(w http.ResponseWriter, r *http.Request) {
	cred := credentialFromContext(r.Context())
	if cred == nil {
		s.jsonError(w, errors.New("unauthorized"), http.StatusUnauthorized)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}

	if cred.IsTest {
		_ = s.recordTestRequest(r.Context(), cred.ID, r, string(body), http.StatusNoContent)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	var reports []store.OwnTracksReport
	if body[0] == '[' {
		if err := json.Unmarshal(body, &reports); err != nil {
			s.jsonError(w, err, http.StatusBadRequest)
			return
		}
	} else {
		var rep store.OwnTracksReport
		if err := json.Unmarshal(body, &rep); err != nil {
			s.jsonError(w, err, http.StatusBadRequest)
			return
		}
		reports = append(reports, rep)
	}

	for _, rep := range reports {
		if rep.Type != "" && rep.Type != "location" {
			continue
		}
		if !validCoordinates(rep.Lat, rep.Lon) {
			continue
		}
		ts := time.Now().UTC()
		if rep.Tst > 0 {
			ts = time.Unix(rep.Tst, 0).UTC()
		}
		loc := &store.Location{
			PersonID:     cred.PersonID,
			CredentialID: cred.ID,
			Latitude:     rep.Lat,
			Longitude:    rep.Lon,
			Accuracy:     rep.Acc,
			Altitude:     rep.Alt,
			Battery:      rep.Batt,
			Timestamp:    ts,
			Source:       "owntracks",
		}
		if err := s.insertAndBroadcast(r.Context(), loc); err != nil {
			s.jsonError(w, err, http.StatusInternalServerError)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// traccarJSONReport matches the JSON payload sent by the Transistor Software
// background-geolocation plugin (often configured as a "Traccar" endpoint).
type traccarJSONReport struct {
	DeviceID string `json:"device_id"`
	Location struct {
		Timestamp string `json:"timestamp"`
		Coords    struct {
			Latitude  float64 `json:"latitude"`
			Longitude float64 `json:"longitude"`
			Accuracy  float64 `json:"accuracy"`
			Altitude  float64 `json:"altitude"`
			Speed     float64 `json:"speed"`
			Heading   float64 `json:"heading"`
		} `json:"coords"`
		Battery struct {
			Level      float64 `json:"level"`
			IsCharging bool    `json:"is_charging"`
		} `json:"battery"`
		IsMoving bool `json:"is_moving"`
		Manual   bool `json:"manual"`
	} `json:"location"`
}

// handleTraccar accepts Traccar OSMAND-style GET/POST parameters and the
// Transistor Software background-geolocation JSON POST format. Authentication
// can be via device token, Basic auth, query token, or a client-supplied
// device_id in the JSON body.
func (s *Server) handleTraccar(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}

	// Try the JSON payload format first.
	var report traccarJSONReport
	if err := json.Unmarshal(body, &report); err == nil && report.DeviceID != "" {
		cred, err := s.store.FindDeviceCredentialByDeviceID(ctx, report.DeviceID)
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if err := s.store.TouchDeviceCredential(ctx, cred.ID); err != nil {
			s.logger.Warn("failed to touch credential", "error", err)
		}
		if cred.IsTest {
			_ = s.recordTestRequest(ctx, cred.ID, r, string(body), http.StatusNoContent)
			w.WriteHeader(http.StatusNoContent)
			return
		}

		coords := report.Location.Coords
		if !validCoordinates(coords.Latitude, coords.Longitude) {
			s.jsonError(w, errors.New("invalid coordinates"), http.StatusBadRequest)
			return
		}
		ts := time.Now().UTC()
		if report.Location.Timestamp != "" {
			if parsed, err := time.Parse(time.RFC3339Nano, report.Location.Timestamp); err == nil {
				ts = parsed.UTC()
			}
		}
		loc := &store.Location{
			PersonID:     cred.PersonID,
			CredentialID: cred.ID,
			Latitude:     coords.Latitude,
			Longitude:    coords.Longitude,
			Accuracy:     coords.Accuracy,
			Altitude:     coords.Altitude,
			Battery:      int(report.Location.Battery.Level * 100),
			Timestamp:    ts,
			Source:       "traccar",
		}
		if err := s.insertAndBroadcast(ctx, loc); err != nil {
			s.jsonError(w, err, http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Fall back to token-based OSMAND-style requests.
	rawToken := deviceToken(r)
	if rawToken == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	cred, err := s.store.FindDeviceCredentialByToken(ctx, rawToken)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := s.store.TouchDeviceCredential(ctx, cred.ID); err != nil {
		s.logger.Warn("failed to touch credential", "error", err)
	}
	if cred.IsTest {
		_ = s.recordTestRequest(ctx, cred.ID, r, string(body), http.StatusNoContent)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	lat, _ := strconv.ParseFloat(r.URL.Query().Get("lat"), 64)
	lon, _ := strconv.ParseFloat(r.URL.Query().Get("lon"), 64)
	if !validCoordinates(lat, lon) {
		s.jsonError(w, errors.New("invalid coordinates"), http.StatusBadRequest)
		return
	}

	acc, _ := strconv.ParseFloat(r.URL.Query().Get("accuracy"), 64)
	alt, _ := strconv.ParseFloat(r.URL.Query().Get("altitude"), 64)
	batt, _ := strconv.Atoi(r.URL.Query().Get("batt"))

	loc := &store.Location{
		PersonID:     cred.PersonID,
		CredentialID: cred.ID,
		Latitude:     lat,
		Longitude:    lon,
		Accuracy:     acc,
		Altitude:     alt,
		Battery:      batt,
		Timestamp:    time.Now().UTC(),
		Source:       "traccar",
	}
	if err := s.insertAndBroadcast(ctx, loc); err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleWebhook accepts Home Assistant style JSON webhooks.
func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	rawToken := tokenFromRequest(r)
	if rawToken == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	cred, err := s.store.FindDeviceCredentialByToken(r.Context(), rawToken)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	_ = s.store.TouchDeviceCredential(r.Context(), cred.ID)

	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}

	if cred.IsTest {
		_ = s.recordTestRequest(r.Context(), cred.ID, r, string(body), http.StatusNoContent)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	personID, err := strconv.ParseInt(r.PathValue("personID"), 10, 64)
	if err != nil {
		s.jsonError(w, errors.New("invalid person id"), http.StatusBadRequest)
		return
	}
	if personID != cred.PersonID {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var payload store.HomeAssistantWebhook
	if err := json.Unmarshal(body, &payload); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}

	lat := payload.Latitude
	lon := payload.Longitude
	if lat == 0 && lon == 0 {
		lat, _ = strconv.ParseFloat(r.URL.Query().Get("latitude"), 64)
		lon, _ = strconv.ParseFloat(r.URL.Query().Get("longitude"), 64)
	}
	if !validCoordinates(lat, lon) {
		s.jsonError(w, errors.New("invalid coordinates"), http.StatusBadRequest)
		return
	}

	loc := &store.Location{
		PersonID:     personID,
		CredentialID: cred.ID,
		Latitude:     lat,
		Longitude:    lon,
		Accuracy:     payload.EffectiveAccuracy(),
		Altitude:     payload.Altitude,
		Battery:      payload.Battery,
		Timestamp:    time.Now().UTC(),
		Source:       "webhook",
	}
	if err := s.insertAndBroadcast(r.Context(), loc); err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Admin handlers.

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	title := "Admin Login"
	if s.cfg.SiteTitle != "" {
		title = s.cfg.SiteTitle + " Admin"
	}
	s.renderPage(w, r, "login.html", title, nil)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderPage(w, r, "login.html", "Admin Login", map[string]any{"Error": "invalid form"})
		return
	}
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")

	admin, err := s.store.GetAdmin(r.Context(), username)
	if err != nil || !store.CheckPassword(password, admin.PasswordHash) {
		time.Sleep(300 * time.Millisecond)
		s.renderPage(w, r, "login.html", "Admin Login", map[string]any{"Error": "invalid credentials"})
		return
	}

	sess, err := s.store.CreateSession(r.Context(), username, sessionLifetime)
	if err != nil {
		s.renderPage(w, r, "login.html", "Admin Login", map[string]any{"Error": "session error"})
		return
	}
	s.setSessionCookie(w, sess.Token, sess.ExpiresAt)
	w.Header().Set("X-CSRF-Token", sess.CSRFToken)
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	token := sessionFromRequest(r)
	_ = s.store.DeleteSession(r.Context(), token)
	s.clearSessionCookie(w)
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

func (s *Server) handleAdminPage(w http.ResponseWriter, r *http.Request) {
	title := "Admin"
	if s.cfg.SiteTitle != "" {
		title = s.cfg.SiteTitle + " Admin"
	}
	csrfToken := ""
	if token := sessionFromRequest(r); token != "" {
		if sess, err := s.store.GetSession(r.Context(), token); err == nil {
			csrfToken = sess.CSRFToken
		}
	}
	s.renderPage(w, r, "admin.html", title, map[string]any{
		"Username":          usernameFromContext(r.Context()),
		"CSRFToken":         csrfToken,
		"RequestBinEnabled": s.cfg.RequestBinEnabled,
		"UpdateEnabled":     s.cfg.UpdateEnabled,
		"CurrentVersion":    update.Version,
	})
}

func (s *Server) handleAPIListPeople(w http.ResponseWriter, r *http.Request) {
	people, err := s.store.ListPeople(r.Context())
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.json(w, people)
}

func (s *Server) handleAPICreatePerson(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string `json:"name"`
		Color string `json:"color"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Color == "" {
		req.Color = "#3b82f6"
	}
	if err := validatePersonName(req.Name); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if err := validateColor(req.Color); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	p, err := s.store.CreatePerson(r.Context(), req.Name, req.Color)
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.json(w, p)
}

func (s *Server) handleAPIDeletePerson(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if err := s.store.DeletePerson(r.Context(), id); err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAPIUpdatePerson(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	var req struct {
		Hidden *bool `json:"hidden"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if req.Hidden != nil {
		if err := s.store.SetPersonHidden(r.Context(), id, *req.Hidden); err != nil {
			s.jsonError(w, err, http.StatusInternalServerError)
			return
		}
	}
	p, err := s.store.GetPerson(r.Context(), id)
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.json(w, p)
}

func (s *Server) handleAPIListCredentials(w http.ResponseWriter, r *http.Request) {
	creds, err := s.store.ListDeviceCredentials(r.Context())
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.json(w, creds)
}

func (s *Server) handleAPICreateCredential(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PersonID int64  `json:"person_id"`
		Label    string `json:"label"`
		Username string `json:"username"`
		Provider string `json:"provider"`
		DeviceID string `json:"device_id"`
		IsTest   bool   `json:"is_test"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	req.Label = strings.TrimSpace(req.Label)
	if req.Username != "" {
		req.Username = strings.TrimSpace(req.Username)
	}
	if req.DeviceID != "" {
		req.DeviceID = strings.TrimSpace(req.DeviceID)
	}
	var err error
	req.Provider, err = normalizeProvider(req.Provider)
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if err := validateCredentialLabel(req.Label); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if err := validateDeviceID(req.DeviceID); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if req.PersonID <= 0 {
		s.jsonError(w, errors.New("person is required"), http.StatusBadRequest)
		return
	}
	if _, err := s.store.GetPerson(r.Context(), req.PersonID); err != nil {
		s.jsonError(w, errors.New("person not found"), http.StatusBadRequest)
		return
	}

	token, cred, err := s.store.CreateDeviceCredential(r.Context(), req.PersonID, req.Label, req.Username, req.Provider, req.DeviceID, req.IsTest)
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.json(w, map[string]any{
		"credential": cred,
		"token":      token,
	})
}

func (s *Server) handleAPIGetTestLogs(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	logs, err := s.store.ListTestLogsByCredential(r.Context(), id, 50)
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.json(w, logs)
}

// handleRequestBin captures any request to /api/v1/bin/* for debugging new clients.
// It is only registered when cfg.RequestBinEnabled is true.
func (s *Server) handleRequestBin(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if err := s.recordRequestBin(r.Context(), r, string(body)); err != nil {
		s.logger.Error("failed to record request bin log", "error", err)
	}
	s.json(w, map[string]any{"ok": true})
}

func (s *Server) recordRequestBin(ctx context.Context, r *http.Request, body string) error {
	headers, err := json.Marshal(r.Header)
	if err != nil {
		return err
	}
	return s.store.InsertRequestBinLog(ctx, &store.RequestBinLog{
		Method:     r.Method,
		Path:       r.URL.Path,
		Query:      r.URL.RawQuery,
		Headers:    string(headers),
		Body:       body,
		RemoteAddr: r.RemoteAddr,
	})
}

func (s *Server) handleAPIListRequestBin(w http.ResponseWriter, r *http.Request) {
	logs, err := s.store.ListRequestBinLogs(r.Context(), 100)
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.json(w, logs)
}

func (s *Server) handleAPIDeleteRequestBin(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteRequestBinLogs(r.Context()); err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) recordTestRequest(ctx context.Context, credentialID int64, r *http.Request, body string, status int) error {
	headers, err := json.Marshal(r.Header)
	if err != nil {
		return err
	}
	return s.store.InsertTestLog(ctx, &store.TestLog{
		CredentialID:   credentialID,
		Method:         r.Method,
		Path:           r.URL.Path,
		Query:          r.URL.RawQuery,
		Headers:        string(headers),
		Body:           body,
		ResponseStatus: status,
		RemoteAddr:     r.RemoteAddr,
	})
}

func (s *Server) handleAPIDeleteCredential(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if err := s.store.DeleteDeviceCredential(r.Context(), id); err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAPIUpdateCredential(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	var req struct {
		Label    string `json:"label"`
		DeviceID string `json:"device_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	req.Label = strings.TrimSpace(req.Label)
	req.DeviceID = strings.TrimSpace(req.DeviceID)
	if err := validateCredentialLabel(req.Label); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if err := validateDeviceID(req.DeviceID); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if _, err := s.store.GetDeviceCredential(r.Context(), id); err != nil {
		s.jsonError(w, errors.New("credential not found"), http.StatusNotFound)
		return
	}
	if err := s.store.UpdateDeviceCredential(r.Context(), id, req.Label, req.DeviceID); err != nil {
		if errors.Is(err, store.ErrDeviceIDTaken) {
			s.jsonError(w, err, http.StatusConflict)
			return
		}
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	cred, err := s.store.GetDeviceCredential(r.Context(), id)
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.json(w, cred)
}

func (s *Server) handleAPIListAdmins(w http.ResponseWriter, r *http.Request) {
	admins, err := s.store.ListAdmins(r.Context())
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	s.json(w, admins)
}

func (s *Server) handleAPICreateAdmin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if err := validateAdminUsername(req.Username); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if err := validatePassword(req.Password); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if err := s.store.CreateAdmin(r.Context(), req.Username, req.Password); err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAPIUpdateAdmin(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if err := validatePassword(req.Password); err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	admin, err := s.store.GetAdminByID(r.Context(), id)
	if err != nil {
		s.jsonError(w, err, http.StatusNotFound)
		return
	}
	if err := s.store.SetAdminPassword(r.Context(), admin.Username, req.Password); err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAPIDeleteAdmin(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.jsonError(w, err, http.StatusBadRequest)
		return
	}
	if err := s.store.DeleteAdmin(r.Context(), id); err != nil {
		if err.Error() == "cannot delete the last admin" {
			s.jsonError(w, err, http.StatusConflict)
			return
		}
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.templates.Execute(w, name, data); err != nil {
		s.logger.Error("template render failed", "error", err)
	}
}

func (s *Server) json(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.logger.Error("json encode failed", "error", err)
	}
}

func (s *Server) jsonStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.logger.Error("json encode failed", "error", err)
	}
}

func (s *Server) jsonError(w http.ResponseWriter, err error, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	msg := err.Error()
	if code >= http.StatusInternalServerError {
		s.logger.Error("server error", "error", err, "status", code)
		msg = "internal server error"
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func validCoordinates(lat, lon float64) bool {
	return lat >= -90 && lat <= 90 && lon >= -180 && lon <= 180 && (lat != 0 || lon != 0)
}
