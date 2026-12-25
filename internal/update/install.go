package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Method says who owns the installed files, and so how they may be updated.
type Method string

const (
	MethodPortable    Method = "portable"
	MethodHomebrew    Method = "homebrew"
	MethodPackage     Method = "package"
	MethodContainer   Method = "container"
	MethodGo          Method = "go"
	MethodDevelopment Method = "development"
	MethodUnmanaged   Method = "unmanaged"
)

const (
	packageName    = "sql-not-so-lite"
	binaryName     = "sqnsl"
	stagingPattern = ".sqnsl-update-*"
	maxBinaryBytes = 512 << 20
	commandTimeout = 30 * time.Second
	brewTimeout    = 30 * time.Minute

	// EnableTimerCommand turns on the root-owned updater shipped in the Linux packages.
	EnableTimerCommand = "sudo systemctl enable --now sqnsl-update.timer"

	goInstallCommand = "go install " + modulePath + "/cmd/sqnsl@latest"
)

var (
	errNotPublished = errors.New("the new version has not reached Homebrew yet")
	errPinned       = errors.New("the formula is pinned; run brew unpin sql-not-so-lite to allow updates")
	cellarPath      = regexp.MustCompile(`^(.+)/Cellar/` + packageName + `/[^/]+/bin/` + binaryName + `$`)
)

// runner executes a command and returns its standard output.
type runner func(ctx context.Context, env []string, name string, args ...string) (string, error)

func runCommand(ctx context.Context, env []string, name string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, name, args...)
	command.Env = append(os.Environ(), env...)
	// Homebrew and package tools clean up after an interrupt, not after a kill.
	command.Cancel = func() error { return command.Process.Signal(os.Interrupt) }
	command.WaitDelay = 10 * time.Second
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("%s: %w", filepath.Base(name), context.Cause(ctx))
		}
		return "", fmt.Errorf("%s %s: %w: %s", filepath.Base(name), strings.Join(args, " "), err, tail(stderr.String(), 600))
	}
	return stdout.String(), nil
}

func tail(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) > limit {
		text = "..." + text[len(text)-limit:]
	}
	return text
}

// Installation describes the running copy.
type Installation struct {
	Method Method
	// Executable is the resolved path of the running binary.
	Executable string
	// Launch is the path that keeps pointing at the installed version. For
	// Homebrew it is the opt link, because each version has its own directory.
	Launch string

	prefix  string
	format  string
	run     runner
	started os.FileInfo
}

// Detect finds out how the running binary was installed.
func Detect(ctx context.Context, version string) (*Installation, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("find the running executable: %w", err)
	}
	if executable, err = filepath.EvalSymlinks(executable); err != nil {
		return nil, fmt.Errorf("resolve the running executable: %w", err)
	}
	return detect(ctx, version, executable, inContainer(), GoInstallVersion() != "", runCommand)
}

func inContainer() bool {
	if os.Getenv("SQNSL_CONTAINER") != "" {
		return true
	}
	return slices.ContainsFunc([]string{"/.dockerenv", "/run/.containerenv"}, func(marker string) bool {
		_, err := os.Stat(marker)
		return err == nil
	})
}

func detect(ctx context.Context, version, executable string, container, goInstalled bool, run runner) (*Installation, error) {
	installed := &Installation{Executable: executable, Launch: executable, run: run}
	switch match := cellarPath.FindStringSubmatch(executable); {
	case !isRelease(version):
		installed.Method = MethodDevelopment
	case container:
		installed.Method = MethodContainer
	case goInstalled:
		installed.Method = MethodGo
	case match != nil:
		installed.Method = MethodHomebrew
		installed.prefix = match[1]
		installed.Launch = filepath.Join(match[1], "opt", packageName, "bin", binaryName)
	default:
		installed.format = packageFormat(ctx, executable, run)
		switch {
		case installed.format != "":
			installed.Method = MethodPackage
		case slices.Contains([]string{"/usr/bin", "/usr/sbin", "/bin", "/sbin"}, filepath.Dir(executable)),
			strings.HasPrefix(executable, "/nix/store/"):
			installed.Method = MethodUnmanaged
		default:
			installed.Method = MethodPortable
		}
	}
	info, err := os.Stat(installed.Launch)
	if err != nil {
		return nil, fmt.Errorf("inspect the installed executable: %w", err)
	}
	installed.started = info
	return installed, nil
}

func packageFormat(ctx context.Context, executable string, run runner) string {
	if runtime.GOOS != "linux" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	if output, err := run(ctx, nil, "dpkg-query", "--search", executable); err == nil && strings.HasPrefix(output, packageName+":") {
		return "deb"
	}
	if output, err := run(ctx, nil, "rpm", "--query", "--file", "--queryformat", "%{NAME}", executable); err == nil && output == packageName {
		return "rpm"
	}
	return ""
}

// changedOnDisk reports whether something else replaced the installed binary
// since this process started.
func (i *Installation) changedOnDisk() bool {
	info, err := os.Stat(i.Launch)
	return err == nil && (!os.SameFile(info, i.started) || !info.ModTime().Equal(i.started.ModTime()))
}

func (i *Installation) versionOf(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	output, err := i.run(ctx, nil, path, "version")
	if err != nil {
		return "", err
	}
	version, found := strings.CutPrefix(strings.TrimSpace(output), packageName+" ")
	if !found {
		return "", fmt.Errorf("%s reported an unexpected version: %q", path, tail(output, 100))
	}
	return version, nil
}

func (i *Installation) requireVersion(ctx context.Context, path, want string) error {
	got, err := i.versionOf(ctx, path)
	if err != nil {
		return rejected(fmt.Errorf("the new version does not run on this system: %w", err))
	}
	if got != want {
		return rejected(fmt.Errorf("the new executable reports version %s instead of %s", got, want))
	}
	return nil
}

// Plan is an update that is ready to start.
type Plan struct {
	Version string
	// Candidate is the new executable to try before switching.
	Candidate string
	// commit makes the candidate the installed version.
	commit func() error
	launch string
	staged string
}

// Commit makes the proven candidate the installed version and returns the path to launch.
func (p Plan) Commit() (string, error) {
	if p.commit != nil {
		if err := p.commit(); err != nil {
			return "", err
		}
	}
	p.Discard()
	return p.launch, nil
}

// Discard removes files staged for the update.
func (p Plan) Discard() {
	if p.staged == "" {
		return
	}
	if err := os.RemoveAll(p.staged); err != nil {
		log.Printf("Update: could not remove staged files in %s: %v", p.staged, err)
	}
}

func (i *Installation) install(ctx context.Context, source *Source, current string, release Release, progress func(done, total int64)) (Plan, error) {
	switch i.Method {
	case MethodPortable:
		return i.stagePortable(ctx, source, release, progress)
	case MethodHomebrew:
		return i.upgradeHomebrew(ctx, current)
	default:
		return Plan{}, fmt.Errorf("%s installations cannot be updated by the daemon", i.Method)
	}
}

// adopt plans a switch to a newer binary that another tool already installed.
func (i *Installation) adopt(version string) Plan {
	return Plan{Version: version, Candidate: i.Launch, launch: i.Launch}
}

// stagePortable prepares the new binary next to the installed one, so that
// switching is a single rename on the same filesystem.
func (i *Installation) stagePortable(ctx context.Context, source *Source, release Release, progress func(done, total int64)) (plan Plan, err error) {
	directory := filepath.Dir(i.Executable)
	staged, err := os.MkdirTemp(directory, stagingPattern)
	if err != nil {
		return Plan{}, rejected(fmt.Errorf("cannot write to %s; make it writable by this user or move sqnsl to a folder you own: %w", directory, err))
	}
	plan = Plan{Version: release.Version, Candidate: filepath.Join(staged, binaryName), launch: i.Launch, staged: staged}
	defer func() {
		if err != nil {
			plan.Discard()
		}
	}()

	archive, err := os.OpenFile(filepath.Join(staged, "release.tar.gz"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return Plan{}, fmt.Errorf("stage update: %w", err)
	}
	defer archive.Close()
	name := fmt.Sprintf("%s_%s_%s_%s.tar.gz", packageName, release.Version, runtime.GOOS, runtime.GOARCH)
	if err := source.Download(ctx, release, name, archive, progress); err != nil {
		return Plan{}, err
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return Plan{}, fmt.Errorf("stage update: %w", err)
	}
	if err := extractBinary(archive, plan.Candidate); err != nil {
		return Plan{}, rejected(fmt.Errorf("unpack update: %w", err))
	}
	if err := i.requireVersion(ctx, plan.Candidate, release.Version); err != nil {
		return Plan{}, err
	}
	plan.commit = func() error {
		if i.changedOnDisk() {
			return errors.New("the installed executable was changed by something else during the update")
		}
		if err := os.Rename(plan.Candidate, i.Executable); err != nil {
			return fmt.Errorf("replace the installed executable: %w", err)
		}
		return syncDirectory(directory)
	}
	return plan, nil
}

// extractBinary writes only the sqnsl entry; nothing in the archive can choose a path.
func extractBinary(archive io.Reader, target string) error {
	compressed, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer compressed.Close()
	entries := tar.NewReader(io.LimitReader(compressed, maxBinaryBytes))
	for {
		header, err := entries.Next()
		if err == io.EOF {
			return errors.New("the archive does not contain sqnsl")
		}
		if err != nil {
			return err
		}
		if header.Name != binaryName {
			continue
		}
		if header.Typeflag != tar.TypeReg {
			return errors.New("sqnsl in the archive is not a regular file")
		}
		binary, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(binary, entries)
		return errors.Join(copyErr, binary.Chmod(0o755), binary.Sync(), binary.Close())
	}
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

// removeStaleStaging deletes staging folders left by a crash or power loss.
func (i *Installation) removeStaleStaging() {
	if i.Method != MethodPortable {
		return
	}
	folders, _ := filepath.Glob(filepath.Join(filepath.Dir(i.Executable), stagingPattern))
	for _, folder := range folders {
		info, err := os.Lstat(folder)
		if err != nil || !info.IsDir() || time.Since(info.ModTime()) < 24*time.Hour {
			continue
		}
		if err := os.RemoveAll(folder); err != nil {
			log.Printf("Update: could not remove old staged files in %s: %v", folder, err)
		}
	}
}

// upgradeHomebrew lets Homebrew install its own copy. The old version's folder
// is kept, so the running version survives a failed upgrade.
func (i *Installation) upgradeHomebrew(ctx context.Context, current string) (Plan, error) {
	ctx, cancel := context.WithTimeout(ctx, brewTimeout)
	defer cancel()
	brew := filepath.Join(i.prefix, "bin", "brew")
	formula := i.formula()
	env := []string{"HOMEBREW_NO_AUTO_UPDATE=1", "HOMEBREW_NO_INSTALL_CLEANUP=1", "HOMEBREW_NO_ASK=1", "HOMEBREW_NO_ENV_HINTS=1"}
	if _, err := i.run(ctx, env, brew, "update", "--quiet"); err != nil {
		return Plan{}, err
	}
	output, err := i.run(ctx, env, brew, "info", "--json=v2", "--formula", formula)
	if err != nil {
		return Plan{}, err
	}
	var info struct {
		Formulae []struct {
			Pinned   bool `json:"pinned"`
			Versions struct {
				Stable string `json:"stable"`
			} `json:"versions"`
		} `json:"formulae"`
	}
	if err := json.Unmarshal([]byte(output), &info); err != nil || len(info.Formulae) != 1 {
		return Plan{}, fmt.Errorf("brew info returned an unexpected response for %s", formula)
	}
	available := info.Formulae[0].Versions.Stable
	if !newer(available, current) {
		return Plan{}, errNotPublished
	}
	if info.Formulae[0].Pinned {
		return Plan{}, errPinned
	}
	if _, err := i.run(ctx, env, brew, "upgrade", "--formula", formula); err != nil {
		return Plan{}, rejected(err)
	}
	if err := i.requireVersion(ctx, i.Launch, available); err != nil {
		return Plan{}, err
	}
	return i.adopt(available), nil
}

// formula names the tap the running copy came from, so an unrelated formula
// with the same short name is never installed.
func (i *Installation) formula() string {
	receipt := filepath.Join(filepath.Dir(filepath.Dir(i.Executable)), "INSTALL_RECEIPT.json")
	data, err := os.ReadFile(receipt)
	var body struct {
		Source struct {
			Tap string `json:"tap"`
		} `json:"source"`
	}
	if err == nil {
		err = json.Unmarshal(data, &body)
	}
	if err != nil || body.Source.Tap == "" {
		log.Printf("Update: no tap recorded in %s; using the short formula name", receipt)
		return packageName
	}
	return body.Source.Tap + "/" + packageName
}

func (i *Installation) timerEnabled(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	output, err := i.run(ctx, nil, "systemctl", "is-enabled", "sqnsl-update.timer")
	return err == nil && strings.TrimSpace(output) == "enabled"
}

// Check returns the newest stable version and whether it is above current.
func Check(ctx context.Context, source *Source, current string) (string, bool, error) {
	release, err := source.Latest(ctx)
	if err != nil {
		return "", false, err
	}
	return release.Version, newer(release.Version, current), nil
}

// UpgradePackage updates a deb or rpm installation. It must run as root; the
// packaged systemd timer calls it. It returns the installed version, or an
// empty string when the current one is already the newest.
func UpgradePackage(ctx context.Context, source *Source, installed *Installation, current string) (string, error) {
	if installed.Method != MethodPackage {
		return "", errors.New("only deb and rpm installations use this command; other installations are updated by the running daemon")
	}
	if os.Geteuid() != 0 {
		return "", fmt.Errorf("package updates need root; to update automatically, run: %s", EnableTimerCommand)
	}
	return installed.upgradePackage(ctx, source, current)
}

func (i *Installation) upgradePackage(ctx context.Context, source *Source, current string) (string, error) {
	release, err := source.Latest(ctx)
	if err != nil {
		return "", err
	}
	if !newer(release.Version, current) {
		return "", nil
	}
	staged, err := os.MkdirTemp("", "sqnsl-package-")
	if err != nil {
		return "", fmt.Errorf("stage package: %w", err)
	}
	defer os.RemoveAll(staged)
	name := fmt.Sprintf("%s_%s_%s_%s.%s", packageName, release.Version, runtime.GOOS, runtime.GOARCH, i.format)
	path := filepath.Join(staged, name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("stage package: %w", err)
	}
	if err := errors.Join(source.Download(ctx, release, name, file, nil), file.Sync(), file.Close()); err != nil {
		return "", err
	}
	// The packages carry no RPM signature; Download has already authenticated them.
	command := []string{"rpm", "--upgrade", "--nosignature", path}
	if i.format == "deb" {
		command = []string{"dpkg", "--install", path}
	}
	if _, err := i.run(ctx, []string{"DEBIAN_FRONTEND=noninteractive"}, command[0], command[1:]...); err != nil {
		return "", err
	}
	if err := i.requireVersion(ctx, i.Launch, release.Version); err != nil {
		return "", err
	}
	return release.Version, nil
}
