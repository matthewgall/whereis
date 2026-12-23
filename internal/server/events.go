package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"whereis.gall.family/internal/store"
)

const maxSSEClients = 100

// Broadcaster sends Server-Sent Events to connected clients.
type Broadcaster struct {
	mu      sync.RWMutex
	clients map[chan *store.PersonLocation]struct{}
}

// NewBroadcaster creates a new SSE broadcaster.
func NewBroadcaster() *Broadcaster {
	return &Broadcaster{
		clients: make(map[chan *store.PersonLocation]struct{}),
	}
}

// Subscribe registers a new client and returns a channel of location updates.
// It returns nil if the maximum number of clients has been reached.
func (b *Broadcaster) Subscribe() chan *store.PersonLocation {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.clients) >= maxSSEClients {
		return nil
	}
	ch := make(chan *store.PersonLocation, 16)
	b.clients[ch] = struct{}{}
	return ch
}

// Unsubscribe removes a client channel.
func (b *Broadcaster) Unsubscribe(ch chan *store.PersonLocation) {
	b.mu.Lock()
	delete(b.clients, ch)
	b.mu.Unlock()
	close(ch)
}

// Broadcast sends a location update to all connected clients.
func (b *Broadcaster) Broadcast(loc *store.PersonLocation) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.clients {
		select {
		case ch <- loc:
		default:
			// Drop if client buffer is full to avoid blocking.
		}
	}
}

// handleEvents serves an SSE stream of location updates.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}

	ch := s.broadcaster.Subscribe()
	if ch == nil {
		http.Error(w, "too many sse clients", http.StatusServiceUnavailable)
		return
	}
	defer s.broadcaster.Unsubscribe(ch)

	// Send an initial comment to establish the connection quickly.
	fmt.Fprintf(w, ":ok\n\n")
	flusher.Flush()

	for {
		select {
		case loc, ok := <-ch:
			if !ok {
				return
			}
			data, err := json.Marshal(loc)
			if err != nil {
				s.logger.Error("failed to marshal sse event", "error", err)
				continue
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}
