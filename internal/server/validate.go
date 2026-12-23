package server

import (
	"errors"
	"regexp"
	"strings"
)

var (
	hexColorRe     = regexp.MustCompile(`^#([0-9A-Fa-f]{6})$`)
	validProviders = map[string]bool{"owntracks": true, "traccar": true, "webhook": true}
)

func validatePersonName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("name is required")
	}
	if len(name) > 100 {
		return errors.New("name must be 100 characters or fewer")
	}
	return nil
}

func validateColor(color string) error {
	if color == "" {
		return nil
	}
	if !hexColorRe.MatchString(color) {
		return errors.New("color must be a hex value like #3b82f6")
	}
	return nil
}

func normalizeProvider(provider string) (string, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		provider = "owntracks"
	}
	if !validProviders[provider] {
		return "", errors.New("provider must be owntracks, traccar, or webhook")
	}
	return provider, nil
}

func validateCredentialLabel(label string) error {
	if strings.TrimSpace(label) == "" {
		return errors.New("label is required")
	}
	if len(label) > 100 {
		return errors.New("label must be 100 characters or fewer")
	}
	return nil
}

func validateDeviceID(deviceID string) error {
	if deviceID == "" {
		return nil
	}
	if len(deviceID) > 100 {
		return errors.New("device id must be 100 characters or fewer")
	}
	if strings.ContainsAny(deviceID, " \t\n\r") {
		return errors.New("device id cannot contain whitespace")
	}
	return nil
}

func validateAdminUsername(username string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		return errors.New("username is required")
	}
	if len(username) > 100 {
		return errors.New("username must be 100 characters or fewer")
	}
	return nil
}

func validatePassword(password string) error {
	if password == "" {
		return errors.New("password is required")
	}
	if len(password) < 8 {
		return errors.New("password must be at least 8 characters")
	}
	return nil
}
