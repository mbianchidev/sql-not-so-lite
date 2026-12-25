package update

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// The trial contract between an old daemon and the new version it starts:
// the new version gets trialEnv, reports "ready VERSION" on descriptor 3 once
// its listeners are up, and exits when its standard input closes. Releases must
// keep honoring it, or older installations will refuse to update to them.
const (
	trialEnv       = "SQNSL_UPDATE_TRIAL"
	trialReadyFD   = 3
	trialStart     = 90 * time.Second
	trialStop      = 30 * time.Second
	trialLogsBytes = 2000
)

// Trial starts the candidate, waits until it serves, and stops it again.
// The caller must have released the ports. A nil result means the candidate
// works with this machine's real configuration and data.
func Trial(ctx context.Context, plan Plan) error {
	ctx, cancel := context.WithTimeoutCause(ctx, trialStart, errors.New("it did not become ready in time"))
	defer cancel()

	readyReader, readyWriter, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("start the new version: %w", err)
	}
	defer readyReader.Close()
	command := exec.Command(plan.Candidate, "start")
	command.Env = append(os.Environ(), trialEnv+"=1")
	command.ExtraFiles = []*os.File{readyWriter}
	logs := &tailWriter{limit: trialLogsBytes}
	command.Stdout, command.Stderr = os.Stdout, io.MultiWriter(os.Stderr, logs)
	command.WaitDelay = time.Second
	stdin, err := command.StdinPipe()
	if err != nil {
		readyWriter.Close()
		return fmt.Errorf("start the new version: %w", err)
	}
	err = command.Start()
	readyWriter.Close()
	if err != nil {
		return fmt.Errorf("start the new version: %w", err)
	}

	ready := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(readyReader).ReadString('\n')
		ready <- strings.TrimSpace(line)
	}()
	var failure error
	select {
	case line := <-ready:
		if line != "ready "+plan.Version {
			failure = errors.New("it stopped before it was ready")
		}
	case <-ctx.Done():
		failure = context.Cause(ctx)
	}

	stdin.Close()
	exited := make(chan error, 1)
	go func() { exited <- command.Wait() }()
	select {
	case err = <-exited:
	case <-time.After(trialStop):
		log.Printf("Update: version %s did not stop after its trial; killing it", plan.Version)
		err = errors.Join(errors.New("it did not stop when asked"), command.Process.Kill())
		<-exited
	}
	if failure = errors.Join(failure, err); failure != nil {
		return fmt.Errorf("version %s failed its start check: %w: %s", plan.Version, failure, logs)
	}
	return nil
}

type tailWriter struct {
	limit int
	data  []byte
}

func (w *tailWriter) Write(data []byte) (int, error) {
	w.data = append(w.data, data...)
	if extra := len(w.data) - w.limit; extra > 0 {
		w.data = append(w.data[:0], w.data[extra:]...)
	}
	return len(data), nil
}

func (w *tailWriter) String() string { return strings.TrimSpace(string(w.data)) }

// InTrial reports whether this process is a new version being tried out by an
// older daemon.
func InTrial() bool { return os.Getenv(trialEnv) != "" }

// ReportReady tells the older daemon that this version serves, and returns a
// channel that closes when the trial is over.
func ReportReady(version string) (<-chan struct{}, error) {
	pipe := os.NewFile(trialReadyFD, "update-ready")
	if pipe == nil {
		return nil, errors.New("update trial has no readiness pipe")
	}
	_, err := fmt.Fprintf(pipe, "ready %s\n", version)
	if err = errors.Join(err, pipe.Close()); err != nil {
		return nil, fmt.Errorf("report readiness: %w", err)
	}
	over := make(chan struct{})
	go func() {
		defer close(over)
		_, _ = io.Copy(io.Discard, os.Stdin)
	}()
	return over, nil
}

// Launch replaces this process with the installed version. The process ID stays
// the same, so launchd, systemd and Homebrew services keep tracking it.
func Launch(path string) error {
	return fmt.Errorf("start %s: %w", path, syscall.Exec(path, append([]string{path}, os.Args[1:]...), os.Environ()))
}
