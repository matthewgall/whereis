package server

import (
	"math"

	"whereis.gall.family/internal/store"
)

// obfuscateLocation rounds coordinates to reduce precision on the public map.
// Admin views should not use this function.
func (s *Server) obfuscateLocation(pl *store.PersonLocation) {
	if pl == nil || pl.Location == nil || !s.cfg.ObfuscatePublicLocations || s.cfg.PublicLocationPrecision < 0 {
		return
	}
	loc := pl.Location
	loc.Latitude = round(loc.Latitude, s.cfg.PublicLocationPrecision)
	loc.Longitude = round(loc.Longitude, s.cfg.PublicLocationPrecision)
	// Accuracy becomes meaningless after rounding; clear it so the UI doesn't
	// draw a precise circle around an imprecise point.
	loc.Accuracy = 0
	loc.Obfuscated = true
}

func round(v float64, decimals int) float64 {
	if decimals < 0 {
		return v
	}
	p := math.Pow(10, float64(decimals))
	return math.Round(v*p) / p
}
