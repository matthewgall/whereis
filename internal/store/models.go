// Package store provides persistence models and database access.
package store

import "time"

// Person is a tracked individual (e.g., family member).
type Person struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Color     string    `json:"color"`
	Hidden    bool      `json:"hidden"`
	CreatedAt time.Time `json:"created_at"`
}

// Location is a single location report.
type Location struct {
	ID           int64     `json:"id"`
	PersonID     int64     `json:"person_id"`
	CredentialID int64     `json:"credential_id,omitempty"`
	Latitude     float64   `json:"lat"`
	Longitude    float64   `json:"lon"`
	Accuracy     float64   `json:"accuracy,omitempty"`
	Altitude     float64   `json:"altitude,omitempty"`
	Battery      int       `json:"battery,omitempty"`
	Timestamp    time.Time `json:"timestamp"`
	Source       string    `json:"source"`
	Obfuscated   bool      `json:"obfuscated,omitempty"`
}

// PersonLocation is the latest location for a person.
type PersonLocation struct {
	Person
	Location *Location `json:"location,omitempty"`
}

// DeviceCredential limits inbound location updates to a specific
// device/app integration and maps reports to a Person.
type DeviceCredential struct {
	ID        int64      `json:"id"`
	PersonID  int64      `json:"person_id"`
	Label     string     `json:"label"`
	Username  string     `json:"username,omitempty"`
	Token     string     `json:"token,omitempty"`
	Provider  string     `json:"provider"`
	DeviceID  string     `json:"device_id,omitempty"`
	IsTest    bool       `json:"is_test"`
	LastUsed  *time.Time `json:"last_used,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// TestLog captures a raw request received by a test credential for debugging.
type TestLog struct {
	ID             int64     `json:"id"`
	CredentialID   int64     `json:"credential_id"`
	Method         string    `json:"method"`
	Path           string    `json:"path"`
	Query          string    `json:"query"`
	Headers        string    `json:"headers"`
	Body           string    `json:"body,omitempty"`
	ResponseStatus int       `json:"response_status"`
	RemoteAddr     string    `json:"remote_addr"`
	CreatedAt      time.Time `json:"created_at"`
}

// RequestBinLog captures a raw request to the optional unauthenticated request bin.
type RequestBinLog struct {
	ID         int64     `json:"id"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Query      string    `json:"query"`
	Headers    string    `json:"headers"`
	Body       string    `json:"body,omitempty"`
	RemoteAddr string    `json:"remote_addr"`
	CreatedAt  time.Time `json:"created_at"`
}

// AdminUser is a back-office user.
type AdminUser struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
}

// Session stores a logged-in admin session token.
type Session struct {
	Token     string
	Username  string
	CSRFToken string
	ExpiresAt time.Time
}

// OwnTracksReport represents the JSON payload OwnTracks publishes over HTTP.
type OwnTracksReport struct {
	Type  string  `json:"_type"`
	TID   string  `json:"tid"`
	Topic string  `json:"topic"`
	Lat   float64 `json:"lat"`
	Lon   float64 `json:"lon"`
	Acc   float64 `json:"acc"`
	Alt   float64 `json:"alt"`
	Batt  int     `json:"batt"`
	Tst   int64   `json:"tst"`
}

// HomeAssistantWebhook is a generic Home Assistant webhook payload.
type HomeAssistantWebhook struct {
	PersonID    int64   `json:"person_id"`
	Latitude    float64 `json:"latitude"`
	Longitude   float64 `json:"longitude"`
	Accuracy    float64 `json:"accuracy,omitempty"`
	GPSAccuracy float64 `json:"gps_accuracy,omitempty"`
	Altitude    float64 `json:"altitude,omitempty"`
	Battery     int     `json:"battery,omitempty"`
}

// EffectiveAccuracy returns gps_accuracy if present, otherwise accuracy.
func (h HomeAssistantWebhook) EffectiveAccuracy() float64 {
	if h.GPSAccuracy > 0 {
		return h.GPSAccuracy
	}
	return h.Accuracy
}
