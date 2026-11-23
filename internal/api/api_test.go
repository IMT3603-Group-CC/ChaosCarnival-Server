package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/IMT3603-Group-CC/ChaosCarnival-Server/internal/session"
)

type fakeRelay struct{ fail bool }

func (f *fakeRelay) OpenGame(session.Session) error {
	if f.fail {
		return errors.New("port busy")
	}
	return nil
}

func newTestServer(t *testing.T, relay *fakeRelay) (*httptest.Server, *session.Store) {
	t.Helper()
	store := session.NewStore([]int{7701, 7702}, 0, time.Minute)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := httptest.NewServer(New(store, relay, 7700, false, logger).Handler())
	t.Cleanup(server.Close)
	return server, store
}

func do(t *testing.T, method, url, token, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	var out map[string]any
	json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out
}

func TestSessionLifecycle(t *testing.T) {
	server, store := newTestServer(t, &fakeRelay{})

	status, created := do(t, "POST", server.URL+"/v1/sessions", "", `{"name":"Simen","version":"1.0"}`)
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, created)
	}
	token := created["hostToken"].(string)
	s := created["session"].(map[string]any)
	id := s["id"].(string)
	if created["tunnelPort"].(float64) != 7700 || s["gamePort"].(float64) != 7701 || s["maxPlayers"].(float64) != 4 {
		t.Fatalf("unexpected create response %v", created)
	}

	// Not listed until the host's game has registered over the tunnel.
	_, list := do(t, "GET", server.URL+"/v1/sessions?version=1.0", "", "")
	if n := len(list["sessions"].([]any)); n != 0 {
		t.Fatalf("listed %d sessions before the host registered", n)
	}
	store.Register(token)
	_, list = do(t, "GET", server.URL+"/v1/sessions?version=1.0", "", "")
	if n := len(list["sessions"].([]any)); n != 1 {
		t.Fatalf("listed %d sessions, want 1", n)
	}
	_, list = do(t, "GET", server.URL+"/v1/sessions?version=2.0", "", "")
	if n := len(list["sessions"].([]any)); n != 0 {
		t.Fatalf("other version listed %d sessions", n)
	}

	if status, _ := do(t, "PATCH", server.URL+"/v1/sessions/"+id, "wrong", `{"players":2}`); status != http.StatusForbidden {
		t.Fatalf("patch with wrong token: %d", status)
	}
	status, updated := do(t, "PATCH", server.URL+"/v1/sessions/"+id, token, `{"players":3,"open":false}`)
	if status != http.StatusOK || updated["session"].(map[string]any)["players"].(float64) != 3 {
		t.Fatalf("patch: %d %v", status, updated)
	}
	_, list = do(t, "GET", server.URL+"/v1/sessions", "", "")
	if n := len(list["sessions"].([]any)); n != 0 {
		t.Fatalf("closed session still listed")
	}

	if status, _ := do(t, "DELETE", server.URL+"/v1/sessions/"+id, token, ""); status != http.StatusNoContent {
		t.Fatalf("delete: %d", status)
	}
	if status, _ := do(t, "DELETE", server.URL+"/v1/sessions/"+id, token, ""); status != http.StatusNotFound {
		t.Fatalf("second delete: %d", status)
	}
}

func TestCreateValidation(t *testing.T) {
	server, _ := newTestServer(t, &fakeRelay{})

	bad := []string{
		`not json`,
		`{"name":""}`,
		`{"name":"   "}`,
		`{"name":"` + strings.Repeat("x", 33) + `"}`,
		`{"name":"A","maxPlayers":1}`,
		`{"name":"A","maxPlayers":9}`,
		`{"name":"A","version":"` + strings.Repeat("v", 65) + `"}`,
	}
	for _, body := range bad {
		if status, _ := do(t, "POST", server.URL+"/v1/sessions", "", body); status != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", body, status)
		}
	}
}

func TestCreateWhenFullOrPortFails(t *testing.T) {
	server, store := newTestServer(t, &fakeRelay{})
	do(t, "POST", server.URL+"/v1/sessions", "", `{"name":"A"}`)
	do(t, "POST", server.URL+"/v1/sessions", "", `{"name":"B"}`)
	if status, _ := do(t, "POST", server.URL+"/v1/sessions", "", `{"name":"C"}`); status != http.StatusServiceUnavailable {
		t.Fatalf("full server: got %d, want 503", status)
	}
	if store.Count() != 2 {
		t.Fatalf("count %d", store.Count())
	}

	failing, failingStore := newTestServer(t, &fakeRelay{fail: true})
	if status, _ := do(t, "POST", failing.URL+"/v1/sessions", "", `{"name":"A"}`); status != http.StatusInternalServerError {
		t.Fatalf("port failure: got %d, want 500", status)
	}
	if failingStore.Count() != 0 {
		t.Fatalf("session kept after its port failed to open")
	}
}

func TestHealth(t *testing.T) {
	server, _ := newTestServer(t, &fakeRelay{})
	status, body := do(t, "GET", server.URL+"/healthz", "", "")
	if status != http.StatusOK || body["status"] != "ok" {
		t.Fatalf("health: %d %v", status, body)
	}
}
