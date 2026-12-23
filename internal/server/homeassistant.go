package server

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"time"
)

// haPerson is a Home Assistant friendly view of a person and their latest
// known position. Coordinates are full precision (public obfuscation is not
// applied) because this endpoint is only reachable with the read token or an
// admin session.
type haPerson struct {
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	Slug        string  `json:"slug"`
	Color       string  `json:"color"`
	HasLocation bool    `json:"has_location"`
	Latitude    float64 `json:"latitude,omitempty"`
	Longitude   float64 `json:"longitude,omitempty"`
	Accuracy    float64 `json:"accuracy,omitempty"`
	Altitude    float64 `json:"altitude,omitempty"`
	Battery     int     `json:"battery,omitempty"`
	Source      string  `json:"source,omitempty"`
	Timestamp   string  `json:"timestamp,omitempty"`
	AgeSeconds  int64   `json:"age_seconds,omitempty"`
}

// handleAPIHAStatus serves GET /api/ha/people.
//
// It returns every tracked person (including map-hidden ones, since this is a
// private, trusted consumer) with their latest position. Authentication is a
// static bearer token (cfg.HAReadToken) so Home Assistant can poll it via a
// REST sensor, or an existing admin session for browser testing.
func (s *Server) handleAPIHAStatus(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeHA(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// includeHidden=true: the HA token is a trusted, private reader.
	latest, err := s.store.LatestLocations(r.Context(), s.cfg.StaleTimeout, true)
	if err != nil {
		s.jsonError(w, err, http.StatusInternalServerError)
		return
	}

	now := time.Now().UTC()
	people := make([]haPerson, 0, len(latest))
	for i := range latest {
		pl := latest[i]
		p := haPerson{
			ID:    pl.ID,
			Name:  pl.Name,
			Slug:  haSlug(pl.Name),
			Color: pl.Color,
		}
		if pl.Location != nil {
			p.HasLocation = true
			p.Latitude = pl.Location.Latitude
			p.Longitude = pl.Location.Longitude
			p.Accuracy = pl.Location.Accuracy
			p.Altitude = pl.Location.Altitude
			p.Battery = pl.Location.Battery
			p.Source = pl.Location.Source
			p.Timestamp = pl.Location.Timestamp.UTC().Format(time.RFC3339)
			if age := now.Sub(pl.Location.Timestamp); age >= 0 {
				p.AgeSeconds = int64(age.Seconds())
			}
		}
		people = append(people, p)
	}

	s.json(w, map[string]any{
		"updated": now.Format(time.RFC3339),
		"count":   len(people),
		"people":  people,
	})
}

// authorizeHA allows access with a matching bearer token or an admin session.
// When no token is configured the endpoint is token-locked off and only admin
// sessions succeed, keeping the feature opt-in.
func (s *Server) authorizeHA(r *http.Request) bool {
	if s.cfg.HAReadToken != "" {
		supplied := bearerToken(r)
		if supplied != "" && subtle.ConstantTimeCompare([]byte(supplied), []byte(s.cfg.HAReadToken)) == 1 {
			return true
		}
	}
	return s.isAdmin(r)
}

// haSlug derives a stable, HA-safe entity slug from a display name.
func haSlug(name string) string {
	var b strings.Builder
	prevUnderscore := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore && b.Len() > 0 {
			b.WriteRune('_')
			prevUnderscore = true
		}
	}
	slug := strings.Trim(b.String(), "_")
	if slug == "" {
		return "person"
	}
	return slug
}
