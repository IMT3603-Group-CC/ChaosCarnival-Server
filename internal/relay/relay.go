// Package relay forwards game traffic between players and the player hosting the game, so that nobody has to open
// ports on their router.
//
// Players point their game at one of the relay's game ports, one per session. The host's game keeps a UDP tunnel
// open to the relay's tunnel port (an outbound connection, which home routers allow) and the relay sends each
// player's packets down it, tagged with a client id, and sends the host's replies back to the right player.
package relay

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/IMT3603-Group-CC/ChaosCarnival-Server/internal/protocol"
	"github.com/IMT3603-Group-CC/ChaosCarnival-Server/internal/session"
)

// MaxClientsPerGame bounds how many addresses one game port keeps track of. Reconnecting players use new addresses,
// so this is more than a game's player count.
const MaxClientsPerGame = 32

const bufferSize = 2048

// Relay forwards the traffic of every session. Create it with New.
type Relay struct {
	store         *session.Store
	tunnel        *net.UDPConn
	bindHost      string
	clientTimeout time.Duration
	log           *slog.Logger

	mu    sync.Mutex
	games map[string]*game
	hosts map[netip.AddrPort]*game
}

type game struct {
	sessionID string
	conn      *net.UDPConn
	// host is where the host's tunnel is, as it last registered. Invalid until it registers.
	host    netip.AddrPort
	clients map[netip.AddrPort]*client
	byID    map[uint32]*client
	nextID  uint32
}

type client struct {
	id       uint32
	addr     netip.AddrPort
	lastSeen time.Time
}

// New makes a relay that receives host tunnels on tunnel and opens game ports on bindHost ("" for every address).
// Players silent for clientTimeout are forgotten and the host is told.
func New(store *session.Store, tunnel *net.UDPConn, bindHost string, clientTimeout time.Duration, log *slog.Logger) *Relay {
	return &Relay{
		store:         store,
		tunnel:        tunnel,
		bindHost:      bindHost,
		clientTimeout: clientTimeout,
		log:           log,
		games:         make(map[string]*game),
		hosts:         make(map[netip.AddrPort]*game),
	}
}

// OpenGame starts listening on a session's game port.
func (r *Relay) OpenGame(s session.Session) error {
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: parseBindIP(r.bindHost), Port: s.GamePort})
	if err != nil {
		return fmt.Errorf("open game port %d: %w", s.GamePort, err)
	}

	g := &game{
		sessionID: s.ID,
		conn:      conn,
		clients:   make(map[netip.AddrPort]*client),
		byID:      make(map[uint32]*client),
	}

	r.mu.Lock()
	r.games[s.ID] = g
	r.mu.Unlock()

	go r.serveGame(g)
	return nil
}

// CloseGame stops relaying a session. Safe to call for sessions that are not open.
func (r *Relay) CloseGame(sessionID string) {
	r.mu.Lock()
	g, ok := r.games[sessionID]
	if ok {
		delete(r.games, sessionID)
		if g.host.IsValid() {
			delete(r.hosts, g.host)
		}
	}
	r.mu.Unlock()

	if ok {
		g.conn.Close()
	}
}

// ServeTunnel reads host tunnels until the tunnel socket is closed.
func (r *Relay) ServeTunnel() error {
	buf := make([]byte, bufferSize)
	out := make([]byte, 0, bufferSize)

	for {
		n, from, err := r.tunnel.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			r.log.Warn("tunnel read failed", "err", err)
			continue
		}

		frame, err := protocol.Parse(buf[:n])
		if err != nil {
			continue
		}

		switch frame.Type {
		case protocol.TypeRegister:
			out = r.handleRegister(out[:0], from, string(frame.Payload))
			if len(out) > 0 {
				r.tunnel.WriteToUDPAddrPort(out, from)
			}
		case protocol.TypeData:
			r.handleHostData(from, frame.ClientID, frame.Payload)
		}
	}
}

func (r *Relay) handleRegister(out []byte, from netip.AddrPort, token string) []byte {
	s, ok := r.store.Register(token)
	if !ok {
		return protocol.AppendRejected(out)
	}

	key := normalize(from)

	r.mu.Lock()
	g, ok := r.games[s.ID]
	if ok && g.host != key {
		if g.host.IsValid() {
			delete(r.hosts, g.host)
		} else {
			r.log.Info("host connected", "session", s.ID, "name", s.Name, "gamePort", s.GamePort)
		}
		g.host = key
		r.hosts[key] = g
	}
	r.mu.Unlock()

	if !ok {
		return protocol.AppendRejected(out)
	}
	return protocol.AppendRegisterOK(out)
}

func (r *Relay) handleHostData(from netip.AddrPort, clientID uint32, packet []byte) {
	r.mu.Lock()
	g := r.hosts[normalize(from)]
	var to netip.AddrPort
	var conn *net.UDPConn
	if g != nil {
		if c := g.byID[clientID]; c != nil {
			to, conn = c.addr, g.conn
		}
	}
	r.mu.Unlock()

	if conn != nil {
		conn.WriteToUDPAddrPort(packet, to)
	}
}

func (r *Relay) serveGame(g *game) {
	buf := make([]byte, protocol.MaxPacket)
	out := make([]byte, 0, bufferSize)

	for {
		n, from, err := g.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			r.log.Warn("game port read failed", "session", g.sessionID, "err", err)
			continue
		}

		key := normalize(from)
		now := time.Now()

		r.mu.Lock()
		host := g.host
		c := g.clients[key]
		if c == nil && host.IsValid() && len(g.clients) < MaxClientsPerGame {
			g.nextID++
			c = &client{id: g.nextID, addr: from}
			g.clients[key] = c
			g.byID[c.id] = c
			r.log.Info("player connected", "session", g.sessionID, "client", c.id)
		}
		var id uint32
		if c != nil {
			c.lastSeen = now
			id = c.id
		}
		r.mu.Unlock()

		// Before the host registers there is nobody to send to; the player's game retries its handshake.
		if c == nil || !host.IsValid() {
			continue
		}

		out = protocol.AppendData(out[:0], id, buf[:n])
		r.tunnel.WriteToUDPAddrPort(out, host)
	}
}

// SweepClients forgets players that have been silent for the client timeout and tells their hosts.
func (r *Relay) SweepClients() {
	cutoff := time.Now().Add(-r.clientTimeout)

	type gone struct {
		host netip.AddrPort
		id   uint32
	}
	var goneClients []gone

	r.mu.Lock()
	for _, g := range r.games {
		for key, c := range g.clients {
			if c.lastSeen.Before(cutoff) {
				delete(g.clients, key)
				delete(g.byID, c.id)
				if g.host.IsValid() {
					goneClients = append(goneClients, gone{g.host, c.id})
				}
				r.log.Info("player timed out", "session", g.sessionID, "client", c.id)
			}
		}
	}
	r.mu.Unlock()

	var out []byte
	for _, c := range goneClients {
		out = protocol.AppendClientGone(out[:0], c.id)
		r.tunnel.WriteToUDPAddrPort(out, c.host)
	}
}

// Close stops every game port. The tunnel socket belongs to the caller.
func (r *Relay) Close() {
	r.mu.Lock()
	ids := make([]string, 0, len(r.games))
	for id := range r.games {
		ids = append(ids, id)
	}
	r.mu.Unlock()

	for _, id := range ids {
		r.CloseGame(id)
	}
}

// normalize makes IPv4 addresses received on dual-stack sockets compare equal to plain IPv4 addresses.
func normalize(a netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(a.Addr().Unmap(), a.Port())
}

func parseBindIP(host string) net.IP {
	if host == "" {
		return nil
	}
	return net.ParseIP(host)
}
