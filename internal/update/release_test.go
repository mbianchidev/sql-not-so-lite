package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sigstore/sigstore-go/pkg/testing/ca"
)

const fixtureAsset = "fixture.tar.gz"

func TestNewerOnlyAcceptsHigherStableVersions(t *testing.T) {
	for _, test := range []struct {
		candidate, current string
		want               bool
	}{
		{"1.10.0", "1.9.9", true},
		{"1.0.0", "1.0.0-rc.1", true},
		{"1.0.0", "1.0.0", false},
		{"0.9.0", "1.0.0", false},
		{"1.1.0-rc.1", "1.0.0", false},
		{"1.1", "1.0.0", false},
		{"1.1.0", "dev", false},
	} {
		if got := newer(test.candidate, test.current); got != test.want {
			t.Errorf("newer(%q, %q) = %t, want %t", test.candidate, test.current, got, test.want)
		}
	}
	for version, want := range map[string]bool{"1.0.0": true, "1.0.0-rc.1": true, "dev": false, "1.0.1-dev.abc1234": false} {
		if got := isRelease(version); got != want {
			t.Errorf("isRelease(%q) = %t, want %t", version, got, want)
		}
	}
}

func TestSignatureMustComeFromTheReleaseWorkflowForThatTag(t *testing.T) {
	authority, err := ca.NewVirtualSigstore()
	if err != nil {
		t.Fatal(err)
	}
	artifact := []byte("synthetic checksums")
	signed, err := authority.Sign(signingWorkflow+"1.1.0", signingIssuer, artifact)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyEntity(authority, signingWorkflow+"1.1.0", artifact, signed); err != nil {
		t.Fatalf("genuine signature refused: %v", err)
	}
	if err := verifyEntity(authority, signingWorkflow+"1.1.0", []byte("changed"), signed); !isRejected(err) {
		t.Fatalf("changed file: %v", err)
	}
	if err := verifyEntity(authority, signingWorkflow+"1.2.0", artifact, signed); !isRejected(err) {
		t.Fatalf("signature reused for another version: %v", err)
	}
	foreign, err := authority.Sign("https://github.com/example/fork/.github/workflows/release.yml@refs/tags/v1.1.0", signingIssuer, artifact)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyEntity(authority, signingWorkflow+"1.1.0", artifact, foreign); !isRejected(err) {
		t.Fatalf("signature from another repository: %v", err)
	}
	other, err := ca.NewVirtualSigstore()
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyEntity(other, signingWorkflow+"1.1.0", artifact, signed); !isRejected(err) {
		t.Fatalf("signature from an unknown authority: %v", err)
	}
	if err := verifySignature(authority, signingWorkflow+"1.1.0", artifact, []byte("{}")); !isRejected(err) {
		t.Fatalf("malformed signature: %v", err)
	}
}

func acceptSignature(context.Context, string, []byte, []byte) error { return nil }

// testSource serves version 1.1.0 with a single synthetic asset.
func testSource(t *testing.T, change func(files map[string][]byte)) (*Source, Release) {
	t.Helper()
	data := []byte("synthetic archive")
	files := map[string][]byte{
		fixtureAsset:  data,
		checksumsName: fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(data), fixtureAsset),
		signatureName: []byte("signature"),
	}
	release := Release{Version: "1.1.0", Assets: map[string]int64{}}
	for name, data := range files {
		release.Assets[name] = int64(len(data))
	}
	if change != nil {
		change(files)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, found := files[strings.TrimPrefix(r.URL.Path, "/v1.1.0/")]
		if !found {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	return &Source{APIURL: server.URL + "/v1.1.0/latest", DownloadURL: server.URL, Client: server.Client(), Verify: acceptSignature}, release
}

func TestDownloadRefusesAnythingItCannotAuthenticate(t *testing.T) {
	source, release := testSource(t, nil)
	var downloaded bytes.Buffer
	var last int64
	if err := source.Download(t.Context(), release, fixtureAsset, &downloaded, func(done, _ int64) { last = done }); err != nil {
		t.Fatal(err)
	}
	if downloaded.String() != "synthetic archive" || last != int64(downloaded.Len()) {
		t.Fatalf("downloaded %q, progress %d", downloaded.String(), last)
	}

	for name, test := range map[string]struct {
		files     func(map[string][]byte)
		source    func(*Source, Release)
		permanent bool
	}{
		"changed archive": {files: func(f map[string][]byte) { f[fixtureAsset] = []byte("synthetic ARCHIVE") }, permanent: true},
		"truncated":       {files: func(f map[string][]byte) { f[fixtureAsset] = []byte("synth") }},
		"oversized":       {files: func(f map[string][]byte) { f[fixtureAsset] = make([]byte, 100) }},
		"not in checksums": {files: func(f map[string][]byte) {
			f[checksumsName] = []byte("unrelated\n")
		}, permanent: true},
		"unsigned release":  {source: func(_ *Source, r Release) { delete(r.Assets, signatureName) }, permanent: true},
		"no matching build": {source: func(_ *Source, r Release) { delete(r.Assets, fixtureAsset) }, permanent: true},
		"bad signature": {source: func(s *Source, _ Release) {
			s.Verify = func(context.Context, string, []byte, []byte) error { return rejected(errors.New("bad signature")) }
		}, permanent: true},
	} {
		t.Run(name, func(t *testing.T) {
			source, release := testSource(t, test.files)
			if test.source != nil {
				test.source(source, release)
			}
			err := source.Download(t.Context(), release, fixtureAsset, &bytes.Buffer{}, nil)
			if err == nil {
				t.Fatal("download was accepted")
			}
			if isRejected(err) != test.permanent {
				t.Fatalf("rejected = %t, want %t: %v", isRejected(err), test.permanent, err)
			}
		})
	}
}

func TestLatestRefusesUnstableReleases(t *testing.T) {
	for name, body := range map[string]map[string]any{
		"prerelease tag": {"tag_name": "v1.1.0-rc.1"}, "prerelease flag": {"tag_name": "v1.1.0", "prerelease": true},
		"draft": {"tag_name": "v1.1.0", "draft": true}, "malformed tag": {"tag_name": "latest"},
	} {
		source, _ := testSource(t, func(files map[string][]byte) { files["latest"], _ = json.Marshal(body) })
		if release, err := source.Latest(t.Context()); err == nil {
			t.Errorf("%s accepted as %s", name, release.Version)
		}
	}
}

func TestStalledDownloadFailsWithoutLimitingSlowOnes(t *testing.T) {
	const stall = 200 * time.Millisecond
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 6 {
			_, _ = w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			time.Sleep(stall / 4)
		}
		if r.URL.Path == "/stalled" {
			<-r.Context().Done()
		}
	}))
	defer server.Close()
	source := &Source{Client: server.Client(), stall: stall}
	if written, err := source.stream(t.Context(), server.URL+"/slow", &bytes.Buffer{}, 100, nil); err != nil || written != 6 {
		t.Fatalf("slow download: %d bytes, %v", written, err)
	}
	if _, err := source.stream(t.Context(), server.URL+"/stalled", &bytes.Buffer{}, 100, nil); err == nil || !strings.Contains(err.Error(), "stopped responding") {
		t.Fatalf("stalled download: %v", err)
	}
}

func TestRedirectsStayOnGitHub(t *testing.T) {
	for target, allowed := range map[string]bool{
		"https://release-assets.githubusercontent.com/file": true,
		"https://api.github.com/repositories/1":             true,
		"http://github.com/file":                            false,
		"https://github.com.example.com/file":               false,
		"https://evilgithubusercontent.com/file":            false,
	} {
		parsed, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		if err := checkRedirect(&http.Request{URL: parsed}, nil); (err == nil) != allowed {
			t.Errorf("redirect to %s: %v", target, err)
		}
	}
}
