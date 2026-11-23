package relay

import (
	"bytes"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/IMT3603-Group-CC/ChaosCarnival-Server/internal/protocol"
	"github.com/IMT3603-Group-CC/ChaosCarnival-Server/internal/session"
)

type harness struct {
	t      *testing.T
	store  *session.Store
	relay  *Relay
	tunnel *net.UDPAddr
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).Port
}

func newHarness(t *testing.T, clientTimeout time.Duration) *harness {
	t.Helper()

	tunnel, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}

	store := session.NewStore([]int{freeUDPPort(t)}, 0, time.Minute)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	r := New(store, tunnel, "127.0.0.1", clientTimeout, logger)
	store.OnRemove = func(s session.Session) { r.CloseGame(s.ID) }
	go r.ServeTunnel()

	t.Cleanup(func() {
		r.Close()
		tunnel.Close()
	})

	return &harness{t: t, store: store, relay: r, tunnel: tunnel.LocalAddr().(*net.UDPAddr)}
}

func (h *harness) createSession() (session.Session, string) {
	h.t.Helper()
	s, token, err := h.store.Create("Test", "1.0", 4, "127.0.0.1")
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.relay.OpenGame(s); err != nil {
		h.t.Fatal(err)
	}
	return s, token
}

func dial(t *testing.T, port int) *net.UDPConn {
	t.Helper()
	conn, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func read(t *testing.T, conn *net.UDPConn) []byte {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return buf[:n]
}

func readFrame(t *testing.T, conn *net.UDPConn) protocol.Frame {
	t.Helper()
	frame, err := protocol.Parse(read(t, conn))
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

func expectNothing(t *testing.T, conn *net.UDPConn) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	buf := make([]byte, 4096)
	if n, err := conn.Read(buf); err == nil {
		t.Fatalf("unexpected packet %q", buf[:n])
	}
}

func register(t *testing.T, host *net.UDPConn, token string) protocol.Frame {
	t.Helper()
	if _, err := host.Write(protocol.AppendRegister(nil, token)); err != nil {
		t.Fatal(err)
	}
	return readFrame(t, host)
}

func TestRelaysBothWays(t *testing.T) {
	h := newHarness(t, time.Minute)
	s, token := h.createSession()

	host := dial(t, h.tunnel.Port)
	if f := register(t, host, token); f.Type != protocol.TypeRegisterOK {
		t.Fatalf("register: got type %d", f.Type)
	}

	alice := dial(t, s.GamePort)
	bob := dial(t, s.GamePort)

	alice.Write([]byte("hello from alice"))
	fromAlice := readFrame(t, host)
	if fromAlice.Type != protocol.TypeData || string(fromAlice.Payload) != "hello from alice" {
		t.Fatalf("host got %+v", fromAlice)
	}

	bob.Write([]byte("hello from bob"))
	fromBob := readFrame(t, host)
	if fromBob.ClientID == fromAlice.ClientID {
		t.Fatalf("both players got client id %d", fromBob.ClientID)
	}

	host.Write(protocol.AppendData(nil, fromBob.ClientID, []byte("hi bob")))
	if got := read(t, bob); string(got) != "hi bob" {
		t.Fatalf("bob got %q", got)
	}

	host.Write(protocol.AppendData(nil, fromAlice.ClientID, []byte("hi alice")))
	if got := read(t, alice); string(got) != "hi alice" {
		t.Fatalf("alice got %q", got)
	}

	// The same player keeps the same id.
	alice.Write([]byte("again"))
	if f := readFrame(t, host); f.ClientID != fromAlice.ClientID {
		t.Fatalf("alice's id changed from %d to %d", fromAlice.ClientID, f.ClientID)
	}

	// A large packet passes through whole.
	big := bytes.Repeat([]byte{0xAB}, protocol.MaxPacket)
	alice.Write(big)
	if f := readFrame(t, host); !bytes.Equal(f.Payload, big) {
		t.Fatalf("large packet changed: got %d bytes", len(f.Payload))
	}
}

func TestDropsPlayersBeforeHostRegisters(t *testing.T) {
	h := newHarness(t, time.Minute)
	s, token := h.createSession()

	player := dial(t, s.GamePort)
	player.Write([]byte("too early"))
	time.Sleep(50 * time.Millisecond)

	host := dial(t, h.tunnel.Port)
	register(t, host, token)
	expectNothing(t, host)

	player.Write([]byte("now"))
	if f := readFrame(t, host); string(f.Payload) != "now" {
		t.Fatalf("got %q", f.Payload)
	}
}

func TestRejectsUnknownToken(t *testing.T) {
	h := newHarness(t, time.Minute)
	h.createSession()

	host := dial(t, h.tunnel.Port)
	if f := register(t, host, "not-a-token"); f.Type != protocol.TypeRejected {
		t.Fatalf("got type %d, want REJECTED", f.Type)
	}
}

func TestIgnoresDataFromUnregisteredAddress(t *testing.T) {
	h := newHarness(t, time.Minute)
	s, token := h.createSession()

	host := dial(t, h.tunnel.Port)
	register(t, host, token)
	player := dial(t, s.GamePort)
	player.Write([]byte("hi"))
	id := readFrame(t, host).ClientID

	intruder := dial(t, h.tunnel.Port)
	intruder.Write(protocol.AppendData(nil, id, []byte("spoofed")))
	expectNothing(t, player)
}

func TestHostMovingToNewAddressKeepsWorking(t *testing.T) {
	h := newHarness(t, time.Minute)
	s, token := h.createSession()

	oldHost := dial(t, h.tunnel.Port)
	register(t, oldHost, token)

	newHost := dial(t, h.tunnel.Port)
	register(t, newHost, token)

	player := dial(t, s.GamePort)
	player.Write([]byte("where are you"))
	if f := readFrame(t, newHost); string(f.Payload) != "where are you" {
		t.Fatalf("got %q", f.Payload)
	}
	expectNothing(t, oldHost)
}

func TestDeletedSessionStopsRelaying(t *testing.T) {
	h := newHarness(t, time.Minute)
	s, token := h.createSession()

	host := dial(t, h.tunnel.Port)
	register(t, host, token)

	if err := h.store.Delete(s.ID, token); err != nil {
		t.Fatal(err)
	}

	player := dial(t, s.GamePort)
	player.Write([]byte("anyone?"))
	expectNothing(t, host)

	if f := register(t, host, token); f.Type != protocol.TypeRejected {
		t.Fatalf("deleted session's token still accepted")
	}
}

func TestSilentPlayersAreForgotten(t *testing.T) {
	h := newHarness(t, 50*time.Millisecond)
	s, token := h.createSession()

	host := dial(t, h.tunnel.Port)
	register(t, host, token)
	player := dial(t, s.GamePort)
	player.Write([]byte("hi"))
	id := readFrame(t, host).ClientID

	time.Sleep(100 * time.Millisecond)
	h.relay.SweepClients()

	f := readFrame(t, host)
	if f.Type != protocol.TypeClientGone || f.ClientID != id {
		t.Fatalf("got %+v, want CLIENT_GONE %d", f, id)
	}

	// Coming back counts as a new player.
	player.Write([]byte("back"))
	if f := readFrame(t, host); f.ClientID == id {
		t.Fatalf("returning player reused id %d", id)
	}
}
