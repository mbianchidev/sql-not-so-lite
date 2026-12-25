package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/synctune-open/sql-not-so-lite/internal/activity"
)

type State string

const (
	StateIdle        State = "idle"
	StateDisabled    State = "disabled"
	StateChecking    State = "checking"
	StateDownloading State = "downloading"
	StateInstalling  State = "installing"
	StateWaiting     State = "waiting"
	StateRestarting  State = "restarting"
	StateAvailable   State = "available"
	StateManual      State = "manual"
	StateFailed      State = "failed"
)

type Action string

const (
	ActionCheck   Action = "check"
	ActionInstall Action = "install"
	ActionDefer   Action = "defer"
	ActionPause   Action = "pause"
	ActionResume  Action = "resume"
)

const (
	deferral      = 24 * time.Hour
	failureHold   = 24 * time.Hour
	retryInterval = 30 * time.Minute
	diskInterval  = time.Minute
)

var (
	ErrUnknownAction = errors.New("unknown update action")
	ErrNotAllowed    = errors.New("this installation cannot do that")
)

// Status is what the UI shows.
type Status struct {
	State          State      `json:"state"`
	Method         Method     `json:"method"`
	CurrentVersion string     `json:"current_version"`
	LatestVersion  string     `json:"latest_version,omitempty"`
	Automatic      bool       `json:"automatic"`
	Configurable   bool       `json:"configurable"`
	CanInstall     bool       `json:"can_install"`
	Message        string     `json:"message,omitempty"`
	Error          string     `json:"error,omitempty"`
	Downloaded     int64      `json:"downloaded_bytes,omitempty"`
	Total          int64      `json:"total_bytes,omitempty"`
	CheckedAt      *time.Time `json:"checked_at,omitempty"`
	DeferredUntil  *time.Time `json:"deferred_until,omitempty"`
	LastUpdate     *Completed `json:"last_update,omitempty"`
}

type Completed struct {
	From string    `json:"from"`
	To   string    `json:"to"`
	At   time.Time `json:"at"`
}

type failure struct {
	Version string    `json:"version"`
	Error   string    `json:"error"`
	At      time.Time `json:"at"`
}

// saved is the part of the state that survives restarts.
type saved struct {
	Paused        bool       `json:"paused"`
	DeferredUntil *time.Time `json:"deferred_until,omitempty"`
	Failure       *failure   `json:"failure,omitempty"`
	LastUpdate    *Completed `json:"last_update,omitempty"`
}

type Options struct {
	Version       string
	Enabled       bool
	CheckInterval time.Duration
	StatePath     string
	Source        *Source
	// Detect finds the installation. It runs in the background so that slow
	// package tools never delay startup.
	Detect func(context.Context) (*Installation, error)
	Gate   *activity.Gate
}

// Manager runs update checks in the background and hands ready updates to the daemon.
type Manager struct {
	options Options
	actions chan Action
	ready   chan Plan
	now     func() time.Time

	mu        sync.Mutex
	status    Status
	saved     saved
	installed *Installation
	cancel    context.CancelFunc
}

func NewManager(options Options) *Manager {
	m := &Manager{
		options: options,
		actions: make(chan Action, 1),
		ready:   make(chan Plan, 1),
		now:     time.Now,
		status:  Status{State: StateIdle, CurrentVersion: options.Version},
	}
	data, err := os.ReadFile(options.StatePath)
	if err == nil {
		err = json.Unmarshal(data, &m.saved)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("Update: ignoring unreadable state file %s: %v", options.StatePath, err)
	}
	return m
}

// Ready delivers an installed or staged update. By then no database operation
// is running and none can start, so the daemon must restart.
func (m *Manager) Ready() <-chan Plan { return m.ready }

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	status := m.status
	status.Automatic = m.options.Enabled && !m.saved.Paused && status.Method != MethodDevelopment
	status.Configurable = m.options.Enabled
	status.CanInstall = m.installed != nil && (m.installed.Method == MethodPortable || m.installed.Method == MethodHomebrew)
	status.LastUpdate = m.saved.LastUpdate
	if m.saved.DeferredUntil != nil && m.now().Before(*m.saved.DeferredUntil) {
		status.DeferredUntil = m.saved.DeferredUntil
	}
	return status
}

// Do applies a user's choice. Checking and installing continue in the background.
func (m *Manager) Do(action Action) error {
	status := m.Status()
	switch action {
	case ActionCheck, ActionInstall:
		if status.Method == MethodDevelopment || (action == ActionInstall && !status.CanInstall) {
			return ErrNotAllowed
		}
		if action == ActionInstall {
			if err := m.save(func(s *saved) { s.DeferredUntil = nil }); err != nil {
				return err
			}
		}
		select {
		case m.actions <- action:
		default:
		}
		return nil
	case ActionDefer:
		until := m.now().Add(deferral)
		return m.interrupt(func(s *saved) { s.DeferredUntil = &until })
	case ActionPause, ActionResume:
		if !m.options.Enabled {
			return fmt.Errorf("%w: automatic updates are turned off in the configuration", ErrNotAllowed)
		}
		if action == ActionPause {
			return m.interrupt(func(s *saved) { s.Paused = true })
		}
		if err := m.save(func(s *saved) { s.Paused, s.DeferredUntil = false, nil }); err != nil {
			return err
		}
		return m.Do(ActionCheck)
	default:
		return ErrUnknownAction
	}
}

// interrupt records a choice and stops an update that has not reached the restart.
func (m *Manager) interrupt(change func(*saved)) error {
	if err := m.save(change); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		m.cancel()
	}
	return nil
}

func (m *Manager) save(change func(*saved)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := m.saved
	change(&next)
	data, err := json.Marshal(next)
	if err != nil {
		return fmt.Errorf("save update settings: %w", err)
	}
	if err := writeFile(m.options.StatePath, data); err != nil {
		return fmt.Errorf("save update settings: %w", err)
	}
	m.saved = next
	return nil
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".update-state-*")
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	return os.Rename(file.Name(), path)
}

func (m *Manager) setStatus(change func(*Status)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change(&m.status)
}

func (m *Manager) enter(state State) {
	m.setStatus(func(s *Status) {
		s.State, s.Message, s.Error, s.Downloaded, s.Total = state, "", "", 0, 0
	})
}

// Run checks at startup and then periodically until ctx ends or an update is ready.
func (m *Manager) Run(ctx context.Context) {
	installed, err := m.options.Detect(ctx)
	if err != nil {
		log.Printf("Update: automatic updates are unavailable: %v", err)
		m.setStatus(func(s *Status) {
			s.State, s.Method, s.Error = StateFailed, MethodUnmanaged, err.Error()
		})
		return
	}
	m.mu.Lock()
	m.installed, m.status.Method = installed, installed.Method
	m.mu.Unlock()
	if installed.Method == MethodDevelopment {
		m.enter(StateDisabled)
		return
	}
	installed.removeStaleStaging()
	log.Printf("Update: version %s, %s installation, automatic updates %t", m.options.Version, installed.Method, m.Status().Automatic)

	check := time.NewTimer(0)
	defer check.Stop()
	disk := time.NewTicker(diskInterval)
	defer disk.Stop()
	for {
		var restarting bool
		select {
		case <-ctx.Done():
			return
		case action := <-m.actions:
			restarting = m.attempt(ctx, action == ActionInstall)
		case <-check.C:
			wait := m.options.CheckInterval
			if m.Status().Automatic {
				restarting = m.attempt(ctx, false)
				if m.Status().State == StateFailed {
					wait = min(wait, retryInterval)
				}
			}
			check.Reset(wait)
		case <-disk.C:
			restarting = m.adoptChange(ctx)
		}
		if restarting {
			return
		}
	}
}

// attempt checks for a release and installs it when allowed. It reports whether
// the daemon was asked to restart.
func (m *Manager) attempt(parent context.Context, requested bool) bool {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	m.mu.Lock()
	m.cancel = cancel
	installed := m.installed
	m.mu.Unlock()

	m.enter(StateChecking)
	release, err := m.options.Source.Latest(ctx)
	if err != nil {
		m.fail("", err)
		return false
	}
	now := m.now()
	m.setStatus(func(s *Status) { s.CheckedAt, s.LatestVersion = &now, release.Version })
	if !newer(release.Version, m.options.Version) {
		m.enter(StateIdle)
		return false
	}
	log.Printf("Update: version %s is available (running %s)", release.Version, m.options.Version)
	if message := m.manualSteps(ctx, installed); message != "" {
		m.show(StateManual, message)
		return false
	}
	if !requested && m.held(release.Version) {
		return false
	}

	m.enter(StateInstalling)
	plan, err := installed.install(ctx, m.options.Source, m.options.Version, release, func(done, total int64) {
		m.setStatus(func(s *Status) {
			s.State, s.Downloaded, s.Total = StateDownloading, done, total
			if done == total {
				s.State = StateInstalling
			}
		})
	})
	switch {
	case ctx.Err() != nil:
		m.show(StateAvailable, "")
		return false
	case errors.Is(err, errNotPublished):
		m.show(StateAvailable, "Waiting for Homebrew to publish this version. It is checked again automatically.")
		return false
	case errors.Is(err, errPinned):
		m.show(StateManual, "The Homebrew formula is pinned. Run: brew unpin sql-not-so-lite")
		return false
	case err != nil:
		m.fail(release.Version, err)
		return false
	}
	return m.handOver(ctx, plan)
}

// handOver waits for running database operations and passes the update on.
func (m *Manager) handOver(ctx context.Context, plan Plan) bool {
	m.enter(StateWaiting)
	if err := m.options.Gate.CloseWhenIdle(ctx); err != nil {
		plan.Discard()
		m.show(StateAvailable, "")
		return false
	}
	m.enter(StateRestarting)
	log.Printf("Update: restarting to switch from %s to %s", m.options.Version, plan.Version)
	m.ready <- plan
	return true
}

// adoptChange restarts into a newer version that a package manager or the user
// installed over the running one.
func (m *Manager) adoptChange(parent context.Context) bool {
	if !m.Status().Automatic || !m.installed.changedOnDisk() {
		return false
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	m.mu.Lock()
	m.cancel = cancel
	m.mu.Unlock()
	version, err := m.installed.versionOf(ctx, m.installed.Launch)
	if err != nil {
		// The file may still be mid-copy; the next tick looks again.
		log.Printf("Update: the installed executable changed but cannot be read yet: %v", err)
		return false
	}
	if !newer(version, m.options.Version) || m.held(version) {
		return false
	}
	m.setStatus(func(s *Status) { s.LatestVersion = version })
	return m.handOver(ctx, m.installed.adopt(version))
}

// manualSteps explains what the user must do when the daemon may not replace its own files.
func (m *Manager) manualSteps(ctx context.Context, installed *Installation) string {
	switch installed.Method {
	case MethodContainer:
		return "Pull the new image and recreate the container with the same /data volume."
	case MethodPackage:
		if installed.timerEnabled(ctx) {
			return "The system package updater installs this version within about 6 hours, then the daemon restarts itself."
		}
		return "To install updates automatically, run once: " + EnableTimerCommand
	case MethodGo:
		return "Run: " + goInstallCommand + ". The daemon then restarts itself."
	case MethodUnmanaged:
		return "Update sqnsl with the tool that installed it. The daemon then restarts itself."
	default:
		return ""
	}
}

// held reports whether an automatic update must wait, and shows why.
func (m *Manager) held(version string) bool {
	status := m.Status()
	m.mu.Lock()
	previous := m.saved.Failure
	m.mu.Unlock()
	switch {
	case previous != nil && previous.Version == version && m.now().Sub(previous.At) < failureHold:
		m.setStatus(func(s *Status) { s.State, s.LatestVersion, s.Error = StateFailed, version, previous.Error })
	case !status.Automatic, status.DeferredUntil != nil:
		m.show(StateAvailable, "")
	default:
		return false
	}
	return true
}

func (m *Manager) show(state State, message string) {
	m.enter(state)
	m.setStatus(func(s *Status) { s.Message = message })
}

func (m *Manager) fail(version string, err error) {
	log.Printf("Update: failed, still running %s: %v", m.options.Version, err)
	m.enter(StateFailed)
	m.setStatus(func(s *Status) { s.Error = err.Error() })
	if version != "" && isRejected(err) {
		m.recordFailure(version, err)
	}
}

func (m *Manager) recordFailure(version string, err error) {
	if saveErr := m.save(func(s *saved) { s.Failure = &failure{Version: version, Error: err.Error(), At: m.now()} }); saveErr != nil {
		log.Printf("Update: %v", saveErr)
	}
}

// Abandon records that the daemon could not switch to the planned version.
func (m *Manager) Abandon(plan Plan, err error) {
	log.Printf("Update: switching to %s failed, resuming %s: %v", plan.Version, m.options.Version, err)
	plan.Discard()
	m.recordFailure(plan.Version, err)
}

// Complete records a switch just before the new version starts.
func (m *Manager) Complete(version string) {
	err := m.save(func(s *saved) {
		s.Failure, s.DeferredUntil = nil, nil
		s.LastUpdate = &Completed{From: m.options.Version, To: version, At: m.now()}
	})
	if err != nil {
		log.Printf("Update: %v", err)
	}
}
