package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/synctune-open/sql-not-so-lite/internal/activity"
	"github.com/synctune-open/sql-not-so-lite/internal/config"
	"github.com/synctune-open/sql-not-so-lite/internal/service"
	"github.com/synctune-open/sql-not-so-lite/internal/store"
	"github.com/synctune-open/sql-not-so-lite/internal/update"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type fakeUpdates struct{ actions []update.Action }

func (f *fakeUpdates) Status() update.Status {
	return update.Status{State: update.StateAvailable, CurrentVersion: "1.0.0", LatestVersion: "1.1.0"}
}

func (f *fakeUpdates) Do(action update.Action) error {
	if action == "unknown" {
		return update.ErrUnknownAction
	}
	f.actions = append(f.actions, action)
	return nil
}

func TestUpdateEndpoint(t *testing.T) {
	updates := &fakeUpdates{}
	manager, err := store.NewManager(filepath.Join(t.TempDir(), "data"), 1)
	if err != nil {
		t.Fatal(err)
	}
	gate := &activity.Gate{}
	cfg := config.DefaultConfig()
	cfg.Server.AuthToken = strings.Repeat("synthetic", 4)
	server := NewHTTPServer(service.NewDatabaseService(manager), 0, nil, cfg)
	server.SetUpdates(updates)
	server.SetGate(gate)
	handler, err := server.Handler()
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+cfg.Server.AuthToken)
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}

	if got := call(http.MethodGet, "/api/update", "", map[string]string{"Authorization": ""}); got.Code != http.StatusUnauthorized {
		t.Fatalf("without a token: %d", got.Code)
	}
	if got := call(http.MethodGet, "/api/update", "", nil); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"latest_version":"1.1.0"`) {
		t.Fatalf("status: %d %s", got.Code, got.Body)
	}
	if got := call(http.MethodPost, "/api/update", `{"action":"defer"}`, map[string]string{"Origin": "https://attacker.example"}); got.Code != http.StatusForbidden {
		t.Fatalf("action from another website: %d", got.Code)
	}
	if got := call(http.MethodPost, "/api/update", `{"action":"unknown"}`, nil); got.Code != http.StatusBadRequest {
		t.Fatalf("unknown action: %d", got.Code)
	}
	if got := call(http.MethodPost, "/api/update", `{"action":"install"}`, nil); got.Code != http.StatusAccepted || len(updates.actions) != 1 {
		t.Fatalf("install: %d, actions %v", got.Code, updates.actions)
	}

	gate.Close()
	if got := call(http.MethodGet, "/api/databases", "", nil); got.Code != http.StatusServiceUnavailable || got.Header().Get("Retry-After") == "" {
		t.Fatalf("database request during a restart: %d", got.Code)
	}
	for _, path := range []string{"/api/health", "/api/update"} {
		if got := call(http.MethodGet, path, "", nil); got.Code != http.StatusOK {
			t.Fatalf("%s during a restart: %d", path, got.Code)
		}
	}
	grpcServer := NewGRPCServer(nil, 0, nil, cfg)
	grpcServer.SetGate(gate)
	if _, err := grpcServer.activityUnary(context.Background(), nil, nil, nil); status.Code(err) != codes.Unavailable {
		t.Fatalf("gRPC call during a restart: %v", err)
	}
}
