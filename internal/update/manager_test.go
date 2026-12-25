package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/synctune-open/sql-not-so-lite/internal/activity"
)

// newTestManager runs version 1.0.0 from Homebrew, where 1.1.0 is available.
func newTestManager(t *testing.T) (*Manager, *fakeCommands) {
	t.Helper()
	commands := &fakeCommands{outputs: map[string]string{
		"brew update": "", "brew upgrade": "", "sqnsl version": packageName + " 1.1.0",
		"brew info": `{"formulae":[{"versions":{"stable":"1.1.0"}}]}`,
	}}
	source, _ := testSource(t, func(files map[string][]byte) { files["latest"] = []byte(`{"tag_name":"v1.1.0"}`) })
	installed := homebrewFixture(t, commands)
	m := NewManager(Options{
		Version: "1.0.0", Enabled: true, CheckInterval: time.Hour, Source: source, Gate: &activity.Gate{},
		StatePath: filepath.Join(t.TempDir(), "state.json"),
		Detect:    func(context.Context) (*Installation, error) { return installed, nil },
	})
	m.installed, m.status.Method = installed, installed.Method
	return m, commands
}

func TestAttemptHandsOverANewRelease(t *testing.T) {
	m, _ := newTestManager(t)
	if !m.attempt(t.Context(), false) {
		t.Fatalf("no restart requested: %+v", m.Status())
	}
	if plan := <-m.Ready(); plan.Version != "1.1.0" {
		t.Fatalf("plan = %+v", plan)
	}
	if m.options.Gate.Enter() {
		t.Fatal("database operations are still admitted during the restart")
	}
}

func TestCurrentVersionInstallsNothing(t *testing.T) {
	m, commands := newTestManager(t)
	m.options.Version = "1.1.0"
	if m.attempt(t.Context(), true) || m.Status().State != StateIdle || len(commands.calls) != 0 {
		t.Fatalf("status = %+v, commands = %q", m.Status(), commands.calls)
	}
}

func TestUserCanPauseAndDeferAcrossRestarts(t *testing.T) {
	m, commands := newTestManager(t)
	for _, action := range []Action{ActionDefer, ActionPause} {
		if err := m.Do(action); err != nil {
			t.Fatal(err)
		}
		m = reopen(m)
		if m.attempt(t.Context(), false) || m.Status().State != StateAvailable || len(commands.calls) != 0 {
			t.Fatalf("after %s: status = %+v, commands = %q", action, m.Status(), commands.calls)
		}
	}
	if m.Status().Automatic || m.Status().DeferredUntil == nil {
		t.Fatalf("status = %+v", m.Status())
	}
	if err := m.Do(ActionResume); err != nil {
		t.Fatal(err)
	}
	if status := m.Status(); !status.Automatic || status.DeferredUntil != nil {
		t.Fatalf("status after resuming = %+v", status)
	}
	if !m.attempt(t.Context(), false) {
		t.Fatalf("resumed update did not install: %+v", m.Status())
	}
}

func reopen(m *Manager) *Manager {
	next := NewManager(m.options)
	next.installed, next.status.Method = m.installed, m.status.Method
	return next
}

func TestDeferringStopsAnUpdateThatWaitsForQueries(t *testing.T) {
	m, _ := newTestManager(t)
	m.options.Gate.Enter()
	result := make(chan bool, 1)
	go func() { result <- m.attempt(t.Context(), false) }()
	for deadline := time.Now().Add(5 * time.Second); m.Status().State != StateWaiting; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("status = %+v", m.Status())
		}
	}
	if err := m.Do(ActionDefer); err != nil {
		t.Fatal(err)
	}
	if <-result {
		t.Fatal("deferred update still restarted")
	}
	m.options.Gate.Exit()
	if !m.options.Gate.Enter() {
		t.Fatal("database operations are refused after deferring")
	}
}

func TestFailedReleaseIsNotRetriedForADay(t *testing.T) {
	m, commands := newTestManager(t)
	delete(commands.outputs, "brew upgrade")
	if m.attempt(t.Context(), false) || m.Status().State != StateFailed {
		t.Fatalf("status = %+v", m.Status())
	}
	commands.outputs["brew upgrade"] = ""
	commands.calls = nil
	m = reopen(m)
	if m.attempt(t.Context(), false) || len(commands.calls) != 0 || !strings.Contains(m.Status().Error, "synthetic failure") {
		t.Fatalf("status = %+v, commands = %q", m.Status(), commands.calls)
	}
	m.now = func() time.Time { return time.Now().Add(failureHold) }
	if !m.attempt(t.Context(), false) {
		t.Fatalf("not retried after the hold: %+v", m.Status())
	}
}

func TestNetworkFailureIsShownButNotHeldAgainstTheRelease(t *testing.T) {
	m, _ := newTestManager(t)
	url := m.options.Source.APIURL
	m.options.Source.APIURL = "http://127.0.0.1:1/latest"
	if m.attempt(t.Context(), false) || m.Status().State != StateFailed || m.Status().Error == "" {
		t.Fatalf("status = %+v", m.Status())
	}
	m.options.Source.APIURL = url
	if !m.attempt(t.Context(), false) {
		t.Fatalf("not retried: %+v", m.Status())
	}
}

func TestManagedInstallationsGetInstructionsInstead(t *testing.T) {
	for method, want := range map[Method]string{
		MethodContainer: "new image", MethodGo: goInstallCommand, MethodPackage: EnableTimerCommand, MethodUnmanaged: "tool that installed it",
	} {
		m, _ := newTestManager(t)
		m.installed.Method, m.status.Method = method, method
		if m.attempt(t.Context(), true) || m.Status().State != StateManual || !strings.Contains(m.Status().Message, want) {
			t.Errorf("%s: %+v", method, m.Status())
		}
		if err := m.Do(ActionInstall); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%s: install = %v", method, err)
		}
	}
}

func TestReplacedExecutableIsAdopted(t *testing.T) {
	m, _ := newTestManager(t)
	if m.adoptChange(t.Context()) {
		t.Fatal("restarted without a change")
	}
	replacement := writeExecutable(t, filepath.Join(filepath.Dir(m.installed.Executable), "new"))
	if err := os.Rename(replacement, m.installed.Executable); err != nil {
		t.Fatal(err)
	}
	if !m.adoptChange(t.Context()) {
		t.Fatalf("change ignored: %+v", m.Status())
	}
	if plan := <-m.Ready(); plan.Version != "1.1.0" {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestConfigurationOptOutCannotBeOverridden(t *testing.T) {
	m, _ := newTestManager(t)
	m.options.Enabled = false
	if err := m.Do(ActionResume); !errors.Is(err, ErrNotAllowed) || m.Status().Automatic {
		t.Fatalf("resume = %v, status = %+v", err, m.Status())
	}
	if m.attempt(t.Context(), false) || m.Status().State != StateAvailable {
		t.Fatalf("status = %+v", m.Status())
	}
}
