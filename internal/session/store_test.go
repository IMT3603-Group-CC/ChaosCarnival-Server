package session

import (
	"errors"
	"testing"
	"time"
)

func newTestStore(ports []int, maxPerIP int) (*Store, *time.Time) {
	store := NewStore(ports, maxPerIP, 30*time.Second)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	return store, &now
}

func TestCreateHandsOutLowestFreePort(t *testing.T) {
	store, _ := newTestStore([]int{7702, 7701, 7703}, 0)

	first, _, err := store.Create("A", "1.0", 4, "1.1.1.1")
	if err != nil {
		t.Fatal(err)
	}
	second, token, err := store.Create("B", "1.0", 4, "1.1.1.1")
	if err != nil {
		t.Fatal(err)
	}
	if first.GamePort != 7701 || second.GamePort != 7702 {
		t.Fatalf("ports %d, %d; want 7701, 7702", first.GamePort, second.GamePort)
	}

	if err := store.Delete(second.ID, token); err != nil {
		t.Fatal(err)
	}
	third, _, _ := store.Create("C", "1.0", 4, "1.1.1.1")
	if third.GamePort != 7702 {
		t.Fatalf("freed port not reused: got %d", third.GamePort)
	}
}

func TestCreateLimits(t *testing.T) {
	store, _ := newTestStore([]int{1, 2, 3}, 2)

	for i := 0; i < 2; i++ {
		if _, _, err := store.Create("A", "", 4, "1.1.1.1"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := store.Create("A", "", 4, "1.1.1.1"); !errors.Is(err, ErrTooManyFromIP) {
		t.Fatalf("got %v, want ErrTooManyFromIP", err)
	}
	if _, _, err := store.Create("B", "", 4, "2.2.2.2"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Create("C", "", 4, "3.3.3.3"); !errors.Is(err, ErrFull) {
		t.Fatalf("got %v, want ErrFull", err)
	}
}

func TestAuthorization(t *testing.T) {
	store, _ := newTestStore([]int{1}, 0)
	session, token, _ := store.Create("A", "", 4, "ip")

	players := 3
	if _, err := store.Update(session.ID, "wrong", &players, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("got %v, want ErrForbidden", err)
	}
	if err := store.Delete(session.ID, "wrong"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("got %v, want ErrForbidden", err)
	}
	if err := store.Delete("missing", token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}

	updated, err := store.Update(session.ID, token, &players, nil)
	if err != nil || updated.Players != 3 {
		t.Fatalf("update: %v, players %d", err, updated.Players)
	}

	tooMany := 99
	updated, _ = store.Update(session.ID, token, &tooMany, nil)
	if updated.Players != 4 {
		t.Fatalf("players not clamped: %d", updated.Players)
	}
}

func TestListOpenNeedsRegisteredOpenHostAndVersion(t *testing.T) {
	store, _ := newTestStore([]int{1, 2, 3}, 0)
	registered, token, _ := store.Create("Registered", "1.0", 4, "ip")
	store.Create("Unregistered", "1.0", 4, "ip")
	_, oldToken, _ := store.Create("Old version", "0.9", 4, "ip")

	store.Register(token)
	store.Register(oldToken)

	list := store.ListOpen("1.0")
	if len(list) != 1 || list[0].ID != registered.ID {
		t.Fatalf("got %+v", list)
	}
	if len(store.ListOpen("")) != 2 {
		t.Fatalf("empty version should list every registered session")
	}

	closed := false
	store.Update(registered.ID, token, nil, &closed)
	if len(store.ListOpen("1.0")) != 0 {
		t.Fatalf("closed session still listed")
	}
}

func TestSweepRemovesSilentHosts(t *testing.T) {
	store, now := newTestStore([]int{1, 2}, 0)
	var removed []string
	store.OnRemove = func(s Session) { removed = append(removed, s.Name) }

	_, quietToken, _ := store.Create("Quiet", "", 4, "ip")
	_, aliveToken, _ := store.Create("Alive", "", 4, "ip")
	store.Register(quietToken)

	*now = now.Add(20 * time.Second)
	store.Register(aliveToken)

	*now = now.Add(15 * time.Second)
	if n := store.Sweep(); n != 1 {
		t.Fatalf("swept %d, want 1", n)
	}
	if len(removed) != 1 || removed[0] != "Quiet" {
		t.Fatalf("removed %v", removed)
	}
	if _, ok := store.Register(quietToken); ok {
		t.Fatalf("swept session's token still registers")
	}
}
