package daemon

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/synctune-open/sql-not-so-lite/internal/update"
)

const serverPackage = "github.com/synctune-open/sql-not-so-lite/internal/server"

func buildFixture(t *testing.T, version, flags string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sqnsl")
	build := exec.Command("go", "build", "-ldflags", "-X "+serverPackage+".Version="+version+" "+flags, "-o", path, "./testdata/updatefixture")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fixture %s: %v\n%s", version, err, output)
	}
	return path
}

// releaseServer publishes one release at a time, like GitHub's latest endpoint.
type releaseServer struct {
	mu    sync.Mutex
	files map[string][]byte
}

func (s *releaseServer) publish(t *testing.T, version, binary string) {
	t.Helper()
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	compressed := gzip.NewWriter(&archive)
	entries := tar.NewWriter(compressed)
	if err := entries.WriteHeader(&tar.Header{Name: "sqnsl", Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := entries.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := entries.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("sql-not-so-lite_%s_%s_%s.tar.gz", version, runtime.GOOS, runtime.GOARCH)
	files := map[string][]byte{
		name:                          archive.Bytes(),
		"checksums.txt":               fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(archive.Bytes()), name),
		"checksums.txt.sigstore.json": []byte("synthetic signature for " + version),
	}
	type asset struct {
		Name string `json:"name"`
		Size int    `json:"size"`
	}
	release := struct {
		TagName string  `json:"tag_name"`
		Assets  []asset `json:"assets"`
	}{TagName: "v" + version}
	published := map[string][]byte{}
	for name, data := range files {
		release.Assets = append(release.Assets, asset{name, len(data)})
		published["/v"+version+"/"+name] = data
	}
	if published["/latest"], err = json.Marshal(release); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files = published
}

func (s *releaseServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	data, found := s.files[r.URL.Path]
	s.mu.Unlock()
	if !found {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(data)
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

type runningDaemon struct {
	t   *testing.T
	url string
}

func (d runningDaemon) request(method, path, body string) (int, []byte, error) {
	request, err := http.NewRequest(method, d.url+path, strings.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	return response.StatusCode, data, err
}

func (d runningDaemon) must(method, path, body string) []byte {
	d.t.Helper()
	status, data, err := d.request(method, path, body)
	if err != nil || status >= 300 {
		d.t.Fatalf("%s %s: %d %s %v", method, path, status, data, err)
	}
	return data
}

func (d runningDaemon) waitFor(what string, done func(update.Status) bool) update.Status {
	d.t.Helper()
	var status update.Status
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		code, data, err := d.request(http.MethodGet, "/api/update", "")
		if err != nil || code != http.StatusOK {
			continue
		}
		status = update.Status{}
		if err := json.Unmarshal(data, &status); err != nil {
			d.t.Fatal(err)
		}
		if done(status) {
			return status
		}
	}
	d.t.Fatalf("timed out waiting for %s; last status %+v", what, status)
	return status
}

func TestInstalledReleaseUpdatesItselfAndSurvivesABrokenRelease(t *testing.T) {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			t.Skip("containers are updated by replacing the image")
		}
	}
	releases := &releaseServer{}
	web := httptest.NewServer(releases)
	defer web.Close()

	home := t.TempDir()
	installed := filepath.Join(home, "bin", "sqnsl")
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatal(err)
	}
	old := buildFixture(t, "1.0.0", "")
	if err := os.Rename(old, installed); err != nil {
		t.Fatal(err)
	}
	releases.publish(t, "1.0.0", installed)

	httpPort := freePort(t)
	settings := filepath.Join(home, ".sql-not-so-lite")
	if err := os.MkdirAll(filepath.Join(home, "scan"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(settings, 0o755); err != nil {
		t.Fatal(err)
	}
	configuration := fmt.Appendf(nil, "[server]\nhttp_port = %d\ngrpc_port = %d\n", httpPort, freePort(t))
	if err := os.WriteFile(filepath.Join(settings, "config.toml"), configuration, 0o600); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	command := exec.Command(installed, "start")
	command.Env = append(os.Environ(), "HOME="+home, "SQNSL_SCAN_ROOT="+filepath.Join(home, "scan"), "FIXTURE_RELEASES="+web.URL)
	command.Stdout, command.Stderr = &logs, &logs
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	defer func() {
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-exited:
			if err != nil {
				t.Errorf("daemon stopped uncleanly: %v", err)
			}
		case <-time.After(20 * time.Second):
			_ = command.Process.Kill()
			<-exited
			t.Error("daemon did not stop")
		}
		if t.Failed() {
			t.Logf("daemon logs:\n%s", logs.String())
		}
	}()
	daemon := runningDaemon{t: t, url: fmt.Sprintf("http://127.0.0.1:%d", httpPort)}

	current := daemon.waitFor("first check", func(s update.Status) bool { return s.CheckedAt != nil && s.State == update.StateIdle })
	if current.CurrentVersion != "1.0.0" || current.Method != update.MethodPortable || !current.Automatic {
		t.Fatalf("status of a current installation = %+v", current)
	}
	daemon.must(http.MethodPost, "/api/databases", `{"name":"kept"}`)
	daemon.must(http.MethodPost, "/api/databases/kept/query", `{"sql":"CREATE TABLE notes (body TEXT)"}`)
	daemon.must(http.MethodPost, "/api/databases/kept/query", `{"sql":"INSERT INTO notes VALUES ('survives')"}`)

	releases.publish(t, "1.1.0", buildFixture(t, "1.1.0", ""))
	daemon.must(http.MethodPost, "/api/update", `{"action":"check"}`)
	updated := daemon.waitFor("version 1.1.0", func(s update.Status) bool { return s.CurrentVersion == "1.1.0" })
	if updated.LastUpdate == nil || updated.LastUpdate.From != "1.0.0" || updated.LastUpdate.To != "1.1.0" {
		t.Fatalf("last update = %+v", updated.LastUpdate)
	}
	if rows := daemon.must(http.MethodPost, "/api/databases/kept/query", `{"sql":"SELECT body FROM notes"}`); !bytes.Contains(rows, []byte("survives")) {
		t.Fatalf("data after the update = %s", rows)
	}
	if pid, err := os.ReadFile(filepath.Join(settings, "sqnsl.pid")); err != nil || string(pid) != fmt.Sprint(command.Process.Pid) {
		t.Fatalf("PID file = %q (%v), want the supervised process %d", pid, err, command.Process.Pid)
	}

	daemon.waitFor("the check after the restart", func(s update.Status) bool { return s.CheckedAt != nil && s.State == update.StateIdle })
	releases.publish(t, "1.2.0", buildFixture(t, "1.2.0", "-X main.broken=yes"))
	daemon.must(http.MethodPost, "/api/update", `{"action":"check"}`)
	failed := daemon.waitFor("the broken release to be refused", func(s update.Status) bool {
		return s.State == update.StateFailed && s.LatestVersion == "1.2.0"
	})
	if failed.CurrentVersion != "1.1.0" || !strings.Contains(failed.Error, "synthetic startup failure") {
		t.Fatalf("status after a broken release = %+v", failed)
	}
	if output, err := exec.Command(installed, "version").Output(); err != nil || string(output) != "sql-not-so-lite 1.1.0\n" {
		t.Fatalf("installed version = %q, %v", output, err)
	}
	if rows := daemon.must(http.MethodPost, "/api/databases/kept/query", `{"sql":"SELECT body FROM notes"}`); !bytes.Contains(rows, []byte("survives")) {
		t.Fatalf("data after the failed update = %s", rows)
	}
	entries, err := os.ReadDir(filepath.Dir(installed))
	if err != nil || len(entries) != 1 {
		t.Fatalf("install folder holds %v (%v), want only sqnsl", entries, err)
	}
}
