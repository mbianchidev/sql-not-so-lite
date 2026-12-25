package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// fakeCommands answers commands by the longest matching prefix and records them.
type fakeCommands struct {
	outputs map[string]string
	calls   []string
}

func (f *fakeCommands) run(_ context.Context, _ []string, name string, args ...string) (string, error) {
	call := strings.Join(append([]string{filepath.Base(name)}, args...), " ")
	f.calls = append(f.calls, call)
	best := ""
	for prefix := range f.outputs {
		if strings.HasPrefix(call, prefix) && len(prefix) > len(best) {
			best = prefix
		}
	}
	if best == "" {
		return "", errors.New("synthetic failure: " + call)
	}
	return f.outputs[best], nil
}

func writeExecutable(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("synthetic"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func homebrewFixture(t *testing.T, commands *fakeCommands) *Installation {
	t.Helper()
	prefix := t.TempDir()
	keg := filepath.Join(prefix, "Cellar", packageName, "1.0.0")
	executable := writeExecutable(t, filepath.Join(keg, "bin", binaryName))
	if err := os.WriteFile(filepath.Join(keg, "INSTALL_RECEIPT.json"), []byte(`{"source":{"tap":"example/tap"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(prefix, "opt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(keg, filepath.Join(prefix, "opt", packageName)); err != nil {
		t.Fatal(err)
	}
	installed, err := detect(t.Context(), "1.0.0", executable, false, false, commands.run)
	if err != nil {
		t.Fatal(err)
	}
	return installed
}

func TestDetectRespectsTheOwnerOfTheInstallation(t *testing.T) {
	executable := writeExecutable(t, filepath.Join(t.TempDir(), binaryName))
	none := &fakeCommands{}
	for _, test := range []struct {
		version   string
		container bool
		goInstall bool
		want      Method
	}{
		{"1.0.0", false, false, MethodPortable},
		{"1.0.0", true, false, MethodContainer},
		{"1.0.0", false, true, MethodGo},
		{"1.0.0", true, true, MethodContainer},
		{"dev", false, false, MethodDevelopment},
		{"1.0.1-dev.abc", true, false, MethodDevelopment},
	} {
		installed, err := detect(t.Context(), test.version, executable, test.container, test.goInstall, none.run)
		if err != nil || installed.Method != test.want {
			t.Errorf("detect(%s, container=%t, go=%t) = %+v, %v; want %s", test.version, test.container, test.goInstall, installed, err, test.want)
		}
	}
	if installed := homebrewFixture(t, none); installed.Method != MethodHomebrew || !strings.Contains(installed.Launch, "/opt/") {
		t.Errorf("Homebrew installation = %+v", installed)
	}
	if runtime.GOOS != "linux" {
		return
	}
	for format, commands := range map[string]*fakeCommands{
		"deb": {outputs: map[string]string{"dpkg-query": packageName + ": " + executable}},
		"rpm": {outputs: map[string]string{"rpm --query": packageName}},
	} {
		if installed, err := detect(t.Context(), "1.0.0", executable, false, false, commands.run); err != nil || installed.Method != MethodPackage || installed.format != format {
			t.Errorf("%s installation = %+v, %v", format, installed, err)
		}
	}
}

func TestHomebrewUpdatesOnlyThroughBrew(t *testing.T) {
	info := func(version string, pinned string) string {
		return `{"formulae":[{"pinned":` + pinned + `,"versions":{"stable":"` + version + `"}}]}`
	}
	commands := &fakeCommands{outputs: map[string]string{
		"brew update": "", "brew upgrade": "", "brew info": info("1.1.0", "false"), "sqnsl version": packageName + " 1.1.0\n",
	}}
	installed := homebrewFixture(t, commands)
	plan, err := installed.upgradeHomebrew(t.Context(), "1.0.0")
	if err != nil || plan.Version != "1.1.0" || plan.Candidate != installed.Launch {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
	if !slices.Contains(commands.calls, "brew upgrade --formula example/tap/"+packageName) {
		t.Fatalf("brew calls = %q", commands.calls)
	}

	for name, test := range map[string]struct {
		info string
		want error
	}{"not published yet": {info("1.0.0", "false"), errNotPublished}, "pinned": {info("1.1.0", "true"), errPinned}} {
		commands := &fakeCommands{outputs: map[string]string{"brew update": "", "brew info": test.info}}
		if _, err := homebrewFixture(t, commands).upgradeHomebrew(t.Context(), "1.0.0"); !errors.Is(err, test.want) {
			t.Errorf("%s: %v", name, err)
		}
		if slices.ContainsFunc(commands.calls, func(call string) bool { return strings.HasPrefix(call, "brew upgrade") }) {
			t.Errorf("%s: brew upgrade ran", name)
		}
	}
	commands = &fakeCommands{outputs: map[string]string{"brew update": "", "brew info": info("1.1.0", "false")}}
	if _, err := homebrewFixture(t, commands).upgradeHomebrew(t.Context(), "1.0.0"); !isRejected(err) {
		t.Errorf("failed brew upgrade: %v", err)
	}
}

func TestPackageUpgradeUsesTheSystemPackageTool(t *testing.T) {
	for format, tool := range map[string]string{"deb": "dpkg --install ", "rpm": "rpm --upgrade --nosignature "} {
		name := packageName + "_1.1.0_" + runtime.GOOS + "_" + runtime.GOARCH + "." + format
		source, release := testSource(t, func(files map[string][]byte) {
			files["latest"] = []byte(`{"tag_name":"v1.1.0","assets":[{"name":"` + name + `","size":17},{"name":"checksums.txt","size":1},{"name":"checksums.txt.sigstore.json","size":1}]}`)
			files[name] = files[fixtureAsset]
			files[checksumsName] = bytes.ReplaceAll(files[checksumsName], []byte(fixtureAsset), []byte(name))
		})
		commands := &fakeCommands{outputs: map[string]string{tool: "", "sqnsl version": packageName + " " + release.Version}}
		installed := &Installation{Method: MethodPackage, Launch: binaryName, format: format, run: commands.run}
		if version, err := installed.upgradePackage(t.Context(), source, "1.0.0"); err != nil || version != "1.1.0" {
			t.Fatalf("%s: %q, %v", format, version, err)
		}
		if len(commands.calls) == 0 || !strings.HasPrefix(commands.calls[0], tool) || !strings.HasSuffix(commands.calls[0], name) {
			t.Fatalf("%s calls = %q", format, commands.calls)
		}
		commands.calls = nil
		if version, err := installed.upgradePackage(t.Context(), source, "1.1.0"); err != nil || version != "" || len(commands.calls) != 0 {
			t.Fatalf("%s when current: %q, %v, calls %q", format, version, err, commands.calls)
		}
	}
}

func TestExtractBinaryTakesOnlyTheExecutable(t *testing.T) {
	archive := func(headers ...tar.Header) *bytes.Buffer {
		var data bytes.Buffer
		compressed := gzip.NewWriter(&data)
		entries := tar.NewWriter(compressed)
		for _, header := range headers {
			body := []byte("synthetic")
			if header.Typeflag != tar.TypeReg {
				body = nil
			}
			header.Size, header.Mode = int64(len(body)), 0o777
			if err := entries.WriteHeader(&header); err != nil {
				t.Fatal(err)
			}
			if _, err := entries.Write(body); err != nil {
				t.Fatal(err)
			}
		}
		if err := errors.Join(entries.Close(), compressed.Close()); err != nil {
			t.Fatal(err)
		}
		return &data
	}
	folder := t.TempDir()
	target := filepath.Join(folder, "staged", binaryName)
	if err := os.Mkdir(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := extractBinary(archive(tar.Header{Name: "../escaped", Typeflag: tar.TypeReg}, tar.Header{Name: binaryName, Typeflag: tar.TypeReg}), target); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("staged executable: %v, %v", info, err)
	}
	if entries, err := os.ReadDir(folder); err != nil || len(entries) != 1 {
		t.Fatalf("extraction wrote outside its folder: %v, %v", entries, err)
	}
	link := tar.Header{Name: binaryName, Typeflag: tar.TypeSymlink, Linkname: "/bin/sh"}
	if err := extractBinary(archive(link), target+"-link"); err == nil {
		t.Fatal("symbolic link accepted as the executable")
	}
	if err := extractBinary(archive(tar.Header{Name: "README.md", Typeflag: tar.TypeReg}), target+"-none"); err == nil {
		t.Fatal("archive without the executable accepted")
	}
}

func TestUnwritableInstallationIsReportedBeforeDownloading(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	executable := writeExecutable(t, filepath.Join(t.TempDir(), "bin", binaryName))
	installed, err := detect(t.Context(), "1.0.0", executable, false, false, (&fakeCommands{}).run)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(executable), 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Dir(executable), 0o700)
	if _, err := installed.stagePortable(t.Context(), nil, Release{Version: "1.1.0"}, nil); !isRejected(err) || !strings.Contains(err.Error(), "cannot write") {
		t.Fatalf("error = %v", err)
	}
}
