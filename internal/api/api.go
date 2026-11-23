// Package api is the HTTP API the game uses to host, list and close online sessions.
package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/IMT3603-Group-CC/ChaosCarnival-Server/internal/session"
)

const (
	maxNameLength    = 32
	maxVersionLength = 64
	minPlayers       = 2
	maxPlayers       = 8
	defaultPlayers   = 4
	maxBodyBytes     = 4 << 10
)

// GameOpener starts relaying a session's game port.
type GameOpener interface {
	OpenGame(session.Session) error
}

// Server handles the API. Create it with New and serve it with Handler.
type Server struct {
	store      *session.Store
	relay      GameOpener
	tunnelPort int
	trustProxy bool
	log        *slog.Logger
}

// New makes the API. tunnelPort is told to hosts so their game knows where to open its tunnel. With trustProxy, the
// first X-Forwarded-For address counts as the caller's, for running behind a reverse proxy.
func New(store *session.Store, relay GameOpener, tunnelPort int, trustProxy bool, log *slog.Logger) *Server {
	return &Server{store: store, relay: relay, tunnelPort: tunnelPort, trustProxy: trustProxy, log: log}
}

// Handler returns the API's routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /v1/sessions", s.list)
	mux.HandleFunc("POST /v1/sessions", s.create)
	mux.HandleFunc("PATCH /v1/sessions/{id}", s.update)
	mux.HandleFunc("DELETE /v1/sessions/{id}", s.delete)
	return mux
}

type sessionJSON struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Version    string `json:"version"`
	Players    int    `json:"players"`
	MaxPlayers int    `json:"maxPlayers"`
	Open       bool   `json:"open"`
	GamePort   int    `json:"gamePort"`
}

func toJSON(session session.Session) sessionJSON {
	return sessionJSON{
		ID:         session.ID,
		Name:       session.Name,
		Version:    session.Version,
		Players:    session.Players,
		MaxPlayers: session.MaxPlayers,
		Open:       session.Open,
		GamePort:   session.GamePort,
	}
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "sessions": s.store.Count()})
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	sessions := s.store.ListOpen(r.URL.Query().Get("version"))
	out := make([]sessionJSON, len(sessions))
	for i, session := range sessions {
		out[i] = toJSON(session)
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": out})
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name       string `json:"name"`
		Version    string `json:"version"`
		MaxPlayers int    `json:"maxPlayers"`
	}
	if !readJSON(w, r, &body) {
		return
	}

	name := strings.TrimSpace(body.Name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLength {
		writeError(w, http.StatusBadRequest, "name must be 1 to 32 characters")
		return
	}
	if len(body.Version) > maxVersionLength {
		writeError(w, http.StatusBadRequest, "version is too long")
		return
	}
	if body.MaxPlayers == 0 {
		body.MaxPlayers = defaultPlayers
	}
	if body.MaxPlayers < minPlayers || body.MaxPlayers > maxPlayers {
		writeError(w, http.StatusBadRequest, "maxPlayers must be 2 to 8")
		return
	}

	ip := s.clientIP(r)
	created, token, err := s.store.Create(name, body.Version, body.MaxPlayers, ip)
	switch {
	case errors.Is(err, session.ErrFull), errors.Is(err, session.ErrTooManyFromIP):
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	case err != nil:
		s.log.Error("create session failed", "err", err)
		writeError(w, http.StatusInternalServerError, "could not create the session")
		return
	}

	if err := s.relay.OpenGame(created); err != nil {
		s.log.Error("open game port failed", "err", err)
		s.store.Delete(created.ID, token)
		writeError(w, http.StatusInternalServerError, "could not open a game port")
		return
	}

	s.log.Info("session created", "session", created.ID, "name", created.Name, "version", created.Version,
		"gamePort", created.GamePort, "ip", ip)

	writeJSON(w, http.StatusCreated, map[string]any{
		"session":    toJSON(created),
		"hostToken":  token,
		"tunnelPort": s.tunnelPort,
	})
}

func (s *Server) update(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Players *int  `json:"players"`
		Open    *bool `json:"open"`
	}
	if !readJSON(w, r, &body) {
		return
	}

	updated, err := s.store.Update(r.PathValue("id"), bearerToken(r), body.Players, body.Open)
	if writeStoreError(w, err) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": toJSON(updated)})
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if writeStoreError(w, s.store.Delete(id, bearerToken(r))) {
		return
	}
	s.log.Info("session closed by host", "session", id)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) clientIP(r *http.Request) string {
	if s.trustProxy {
		if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
			first, _, _ := strings.Cut(forwarded, ",")
			return strings.TrimSpace(first)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func bearerToken(r *http.Request) string {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return token
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

// writeStoreError writes the response for a store error and returns true, or returns false if there was none.
func writeStoreError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, session.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, session.ErrForbidden):
		writeError(w, http.StatusForbidden, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
	return true
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
