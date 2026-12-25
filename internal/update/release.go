package update

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	checksumsName    = "checksums.txt"
	signatureName    = "checksums.txt.sigstore.json"
	maxMetadataBytes = 4 << 20
	maxArchiveBytes  = 256 << 20
	metadataTimeout  = time.Minute
	stallTimeout     = 30 * time.Second
)

// rejectedError marks a release that must not be retried automatically soon,
// unlike a network failure.
type rejectedError struct{ error }

func (e rejectedError) Unwrap() error { return e.error }

func rejected(err error) error { return rejectedError{err} }

func isRejected(err error) bool {
	var target rejectedError
	return errors.As(err, &target)
}

// Release is a published stable release and the sizes of its files.
type Release struct {
	Version string
	Assets  map[string]int64
}

// Source finds and downloads authenticated releases from GitHub.
type Source struct {
	APIURL      string
	DownloadURL string
	Client      *http.Client
	Verify      Verifier
	stall       time.Duration
}

func NewSource(verifier Verifier) *Source {
	return &Source{
		APIURL:      "https://api.github.com/repos/" + repository + "/releases/latest",
		DownloadURL: "https://github.com/" + repository + "/releases/download",
		Client:      &http.Client{CheckRedirect: checkRedirect},
		Verify:      verifier,
	}
}

func checkRedirect(request *http.Request, via []*http.Request) error {
	host := request.URL.Hostname()
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	if request.URL.Scheme != "https" || (host != "github.com" && host != "api.github.com" && !strings.HasSuffix(host, ".githubusercontent.com")) {
		return fmt.Errorf("refused redirect to %s://%s", request.URL.Scheme, host)
	}
	return nil
}

// Latest returns the newest stable release. GitHub's latest-release endpoint
// already leaves out drafts and prereleases; the tag is checked again here.
func (s *Source) Latest(ctx context.Context) (Release, error) {
	data, err := s.fetch(ctx, s.APIURL)
	if err != nil {
		return Release{}, fmt.Errorf("check for a new release: %w", err)
	}
	var body struct {
		TagName    string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return Release{}, fmt.Errorf("check for a new release: invalid response: %w", err)
	}
	version, stable := stableVersion(body.TagName)
	if !stable || body.Draft || body.Prerelease {
		return Release{}, fmt.Errorf("check for a new release: %q is not a stable release", body.TagName)
	}
	release := Release{Version: version, Assets: make(map[string]int64, len(body.Assets))}
	for _, asset := range body.Assets {
		release.Assets[asset.Name] = asset.Size
	}
	return release, nil
}

// Download writes one release file to dst after authenticating the release,
// and fails unless the bytes match the signed checksum.
func (s *Source) Download(ctx context.Context, release Release, name string, dst io.Writer, progress func(done, total int64)) error {
	size, found := release.Assets[name]
	if !found {
		return rejected(fmt.Errorf("version %s has no download for this system (%s)", release.Version, name))
	}
	if size <= 0 || size > maxArchiveBytes {
		return rejected(fmt.Errorf("%s has an unexpected size of %d bytes", name, size))
	}
	for _, required := range []string{checksumsName, signatureName} {
		if _, found := release.Assets[required]; !found {
			return rejected(fmt.Errorf("version %s is not signed for automatic updates (%s is missing)", release.Version, required))
		}
	}
	checksums, err := s.fetch(ctx, s.assetURL(release, checksumsName))
	if err != nil {
		return fmt.Errorf("download release checksums: %w", err)
	}
	signature, err := s.fetch(ctx, s.assetURL(release, signatureName))
	if err != nil {
		return fmt.Errorf("download release signature: %w", err)
	}
	verifyCtx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	if err := s.Verify(verifyCtx, release.Version, checksums, signature); err != nil {
		return err
	}
	want, err := checksumFor(checksums, name)
	if err != nil {
		return rejected(err)
	}

	digest := sha256.New()
	written, err := s.stream(ctx, s.assetURL(release, name), io.MultiWriter(dst, digest), size, func(done int64) {
		if progress != nil {
			progress(done, size)
		}
	})
	if err != nil {
		return fmt.Errorf("download %s: %w", name, err)
	}
	if written != size {
		return fmt.Errorf("download %s: received %d of %d bytes", name, written, size)
	}
	if got := hex.EncodeToString(digest.Sum(nil)); got != want {
		return rejected(fmt.Errorf("%s does not match its signed checksum", name))
	}
	return nil
}

func (s *Source) assetURL(release Release, name string) string {
	return s.DownloadURL + "/v" + release.Version + "/" + name
}

func (s *Source) fetch(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	var body bytes.Buffer
	if _, err := s.stream(ctx, url, &body, maxMetadataBytes, nil); err != nil {
		return nil, err
	}
	return body.Bytes(), nil
}

// stream copies a response of at most limit bytes. It gives up when the server
// sends nothing for the stall timeout, however long the whole transfer takes.
func (s *Source) stream(ctx context.Context, url string, dst io.Writer, limit int64, progress func(int64)) (int64, error) {
	stall := s.stall
	if stall == 0 {
		stall = stallTimeout
	}
	errStalled := errors.New("the download stopped responding; check your connection")
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	watchdog := time.AfterFunc(stall, func() { cancel(errStalled) })
	defer watchdog.Stop()
	explain := func(err error) error {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set("User-Agent", "sql-not-so-lite")
	response, err := s.Client.Do(request)
	if err != nil {
		return 0, explain(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusTooManyRequests {
			return 0, fmt.Errorf("GitHub is limiting requests from this network (%s)", response.Status)
		}
		return 0, fmt.Errorf("server returned %s", response.Status)
	}

	var written int64
	buffer := make([]byte, 128<<10)
	for {
		watchdog.Reset(stall)
		n, readErr := response.Body.Read(buffer)
		watchdog.Stop()
		if written+int64(n) > limit {
			return written, fmt.Errorf("response is larger than %d bytes", limit)
		}
		if n > 0 {
			if _, err := dst.Write(buffer[:n]); err != nil {
				return written, err
			}
			written += int64(n)
			if progress != nil {
				progress(written)
			}
		}
		if readErr == io.EOF {
			return written, nil
		}
		if readErr != nil {
			return written, explain(readErr)
		}
	}
}

var checksumLine = regexp.MustCompile(`^([a-f0-9]{64}) [ *](\S+)$`)

func checksumFor(checksums []byte, name string) (string, error) {
	var matches []string
	scanner := bufio.NewScanner(bytes.NewReader(checksums))
	for scanner.Scan() {
		if match := checksumLine.FindStringSubmatch(scanner.Text()); match != nil && match[2] == name {
			matches = append(matches, match[1])
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read release checksums: %w", err)
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("release checksums list %s %d times", name, len(matches))
	}
	return matches[0], nil
}
