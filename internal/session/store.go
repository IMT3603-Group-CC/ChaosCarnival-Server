// Package session keeps the games being hosted: who hosts them, how many players they have, and which game port
// the relay gives each one.
package session

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"sort"
	"sync"
	"time"
)

var (
	// ErrNotFound is returned when no session has the given id.
	ErrNotFound = errors.New("session not found")
	// ErrForbidden is returned when the host token does not match the session.
	ErrForbidden = errors.New("wrong host token")
	// ErrFull is returned when every game port is in use.
	ErrFull = errors.New("the server is hosting as many games as it can")
	// ErrTooManyFromIP is returned when one address already hosts the most sessions it may.
	ErrTooManyFromIP = errors.New("too many games hosted from this address")
)

// Session is a game being hosted. Read it through Store, which copies it.
type Session struct {
	ID         string
	Name       string
	Version    string
	Players    int
	MaxPlayers int
	// Open is false once the game has started: it is hidden from lists, but its traffic is still relayed.
	Open bool
	// GamePort is the UDP port players connect their game to.
	GamePort int
	// HostSeen is true once the host's game has registered over the tunnel.
	HostSeen  bool
	CreatorIP string
	Created   time.Time
	LastSeen  time.Time

	token string
}

// Store holds the sessions. It is safe for concurrent use.
type Store struct {
	mu        sync.Mutex
	sessions  map[string]*Session
	byToken   map[string]*Session
	freePorts []int
	maxPerIP  int
	timeout   time.Duration
	now       func() time.Time

	// OnRemove is called, without the store's lock held, after a session is removed for any reason.
	OnRemove func(Session)
}

// NewStore makes a store that hands out the given game ports, lets each address host at most maxPerIP sessions,
// and removes sessions whose host has not been heard from for timeout.
func NewStore(ports []int, maxPerIP int, timeout time.Duration) *Store {
	free := append([]int(nil), ports...)
	sort.Sort(sort.Reverse(sort.IntSlice(free))) // Pop from the end gives the lowest port first.
	return &Store{
		sessions:  make(map[string]*Session),
		byToken:   make(map[string]*Session),
		freePorts: free,
		maxPerIP:  maxPerIP,
		timeout:   timeout,
		now:       time.Now,
	}
}

// Create adds a session and returns it with its host token.
func (s *Store) Create(name, version string, maxPlayers int, creatorIP string) (Session, string, error) {
	id, err := randomHex(8)
	if err != nil {
		return Session{}, "", err
	}
	token, err := randomHex(32)
	if err != nil {
		return Session{}, "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.maxPerIP > 0 {
		count := 0
		for _, existing := range s.sessions {
			if existing.CreatorIP == creatorIP {
				count++
			}
		}
		if count >= s.maxPerIP {
			return Session{}, "", ErrTooManyFromIP
		}
	}

	if len(s.freePorts) == 0 {
		return Session{}, "", ErrFull
	}
	port := s.freePorts[len(s.freePorts)-1]
	s.freePorts = s.freePorts[:len(s.freePorts)-1]

	now := s.now()
	session := &Session{
		ID:         id,
		Name:       name,
		Version:    version,
		Players:    1,
		MaxPlayers: maxPlayers,
		Open:       true,
		GamePort:   port,
		CreatorIP:  creatorIP,
		Created:    now,
		LastSeen:   now,
		token:      token,
	}
	s.sessions[id] = session
	s.byToken[token] = session

	return *session, token, nil
}

// Get returns a session by id.
func (s *Store) Get(id string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	session, ok := s.sessions[id]
	if !ok {
		return Session{}, false
	}
	return *session, true
}

// ListOpen returns the sessions players can join: open, with a registered host, and for the given game version
// (any version if empty). Oldest first.
func (s *Store) ListOpen(version string) []Session {
	s.mu.Lock()
	defer s.mu.Unlock()

	list := make([]Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		if session.Open && session.HostSeen && (version == "" || session.Version == version) {
			list = append(list, *session)
		}
	}

	sort.Slice(list, func(i, j int) bool { return list[i].Created.Before(list[j].Created) })
	return list
}

// Update changes a session's player count and whether it is open. Nil leaves a value as it is.
func (s *Store) Update(id, token string, players *int, open *bool) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	session, err := s.authorize(id, token)
	if err != nil {
		return Session{}, err
	}

	if players != nil {
		session.Players = max(0, min(*players, session.MaxPlayers))
	}
	if open != nil {
		session.Open = *open
	}
	session.LastSeen = s.now()

	return *session, nil
}

// Delete removes a session at its host's request.
func (s *Store) Delete(id, token string) error {
	s.mu.Lock()
	session, err := s.authorize(id, token)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	removed := s.removeLocked(session)
	s.mu.Unlock()

	s.notifyRemoved(removed)
	return nil
}

// Register marks the session with the given host token as heard from over the tunnel, and returns it.
func (s *Store) Register(token string) (Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	session, ok := s.byToken[token]
	if !ok {
		return Session{}, false
	}
	session.HostSeen = true
	session.LastSeen = s.now()
	return *session, true
}

// Touch marks a session as heard from.
func (s *Store) Touch(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if session, ok := s.sessions[id]; ok {
		session.LastSeen = s.now()
	}
}

// Sweep removes sessions whose host has not been heard from for the timeout, and returns how many it removed.
func (s *Store) Sweep() int {
	s.mu.Lock()
	cutoff := s.now().Add(-s.timeout)
	var removed []Session
	for _, session := range s.sessions {
		if session.LastSeen.Before(cutoff) {
			removed = append(removed, s.removeLocked(session))
		}
	}
	s.mu.Unlock()

	for _, session := range removed {
		s.notifyRemoved(session)
	}
	return len(removed)
}

// Count returns how many sessions there are.
func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func (s *Store) authorize(id, token string) (*Session, error) {
	session, ok := s.sessions[id]
	if !ok {
		return nil, ErrNotFound
	}
	if subtle.ConstantTimeCompare([]byte(session.token), []byte(token)) != 1 {
		return nil, ErrForbidden
	}
	return session, nil
}

func (s *Store) removeLocked(session *Session) Session {
	delete(s.sessions, session.ID)
	delete(s.byToken, session.token)
	s.freePorts = append(s.freePorts, session.GamePort)
	return *session
}

func (s *Store) notifyRemoved(session Session) {
	if s.OnRemove != nil {
		s.OnRemove(session)
	}
}

func randomHex(bytes int) (string, error) {
	b := make([]byte, bytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
