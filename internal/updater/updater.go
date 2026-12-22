// Package updater checks for and applies in-place updates of dnspick itself
// from GitHub Releases.
package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/minio/selfupdate"
	"golang.org/x/mod/semver"
)

const (
	owner = "palemoky"
	repo  = "dnspick"
	app   = "dnspick"

	// maxDownloadSize caps the update archive read to prevent unbounded
	// memory usage from abnormally large or malicious responses.
	maxDownloadSize = 200 << 20 // 200 MB

	// checksumsAsset is the release asset listing the SHA-256 of every
	// archive in sha256sum(1) format. The release workflow publishes it.
	checksumsAsset   = "checksums.txt"
	maxChecksumsSize = 1 << 20 // 1 MB
)

// Base URLs of the GitHub endpoints; variables so tests can point them at a
// local server.
var (
	apiBaseURL      = "https://api.github.com"
	downloadBaseURL = "https://github.com"
)

// DefaultTimeout is the suggested timeout for a check/update operation.
const DefaultTimeout = 60 * time.Second

// newHTTPClient builds an HTTP client with explicit timeouts instead of relying
// on http.DefaultClient (which has no timeout at all).
func newHTTPClient() *http.Client {
	return &http.Client{Timeout: DefaultTimeout}
}

// release is the subset of GitHub API release fields we use.
type release struct {
	TagName string `json:"tag_name"`
	HTMLURL string `json:"html_url"`
}

// CheckResult describes the outcome of an update check.
type CheckResult struct {
	Current   string // current version (may be "dev")
	Latest    string // latest released version, e.g. v2.1.0
	HasUpdate bool   // whether an update is available
	URL       string // URL of the latest release page
}

// Update checks for and, when a newer version exists, replaces the current
// executable in place. Returns the version updated to; if already up to date,
// updated is false.
func Update(ctx context.Context, current string) (latest string, updated bool, err error) {
	res, err := Check(ctx, current)
	if err != nil {
		return "", false, err
	}
	if !res.HasUpdate {
		return res.Latest, false, nil
	}

	bin, err := downloadBinary(ctx, res.Latest)
	if err != nil {
		return res.Latest, false, err
	}
	if err := selfupdate.Apply(bytes.NewReader(bin), selfupdate.Options{}); err != nil {
		// On failure, attempt to roll back to the original file.
		if rerr := selfupdate.RollbackError(err); rerr != nil {
			return res.Latest, false, fmt.Errorf("update failed and rollback failed: %w", rerr)
		}
		return res.Latest, false, fmt.Errorf("update failed (rolled back): %w", err)
	}
	return res.Latest, true, nil
}

// Check queries the latest release on GitHub and compares it to current.
func Check(ctx context.Context, current string) (*CheckResult, error) {
	rel, err := latestRelease(ctx)
	if err != nil {
		return nil, err
	}
	return &CheckResult{
		Current:   current,
		Latest:    rel.TagName,
		HasUpdate: isNewer(current, rel.TagName),
		URL:       rel.HTMLURL,
	}, nil
}

func latestRelease(ctx context.Context) (*release, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/releases/latest", apiBaseURL, owner, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := newHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to query the latest release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to query the latest release: GitHub returned %s", resp.Status)
	}

	var rel release
	if err := json.NewDecoder(resp.Body).Decode(&rel); err != nil {
		return nil, fmt.Errorf("failed to parse release info: %w", err)
	}
	if rel.TagName == "" {
		return nil, fmt.Errorf("no release found")
	}
	return &rel, nil
}

// isNewer reports whether latest is newer than current. When current is not a
// valid semver (e.g. "dev" or a dirty build), an update is always assumed.
func isNewer(current, latest string) bool {
	if !semver.IsValid(current) {
		return true
	}
	return semver.Compare(current, latest) < 0
}

// assetName returns the release archive for the current platform and whether
// it is a zip (Windows) rather than a tar.gz.
func assetName() (name string, isZip bool) {
	base := fmt.Sprintf("%s-%s-%s", app, runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		return base + ".zip", true
	}
	return base + ".tar.gz", false
}

// downloadBinary downloads the archive for the given version matching the
// current platform, verifies it against the release's published checksums and
// extracts the executable from it. A release without a checksum for the
// archive, or an archive that does not match it, is refused: this binary is
// about to replace the running one.
func downloadBinary(ctx context.Context, tag string) ([]byte, error) {
	asset, isZip := assetName()

	// Fetch the (small) checksum list first, so a release that cannot be
	// verified is rejected before the archive is downloaded at all.
	sums, err := fetchAsset(ctx, tag, checksumsAsset, maxChecksumsSize)
	if err != nil {
		return nil, fmt.Errorf("cannot verify the update package: %w", err)
	}
	data, err := fetchAsset(ctx, tag, asset, maxDownloadSize)
	if err != nil {
		return nil, err
	}
	if err := verifyChecksum(asset, data, sums); err != nil {
		return nil, err
	}

	if isZip {
		return binaryFromZip(data)
	}
	return binaryFromTarGz(data)
}

// fetchAsset downloads one asset of the tagged release, refusing a body larger
// than limit rather than silently truncating it.
func fetchAsset(ctx context.Context, tag, name string, limit int64) ([]byte, error) {
	url := fmt.Sprintf("%s/%s/%s/releases/download/%s/%s", downloadBaseURL, owner, repo, tag, name)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := newHTTPClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to download %s: %w", name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to download %s: server returned %s", name, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read %s: %w", name, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("failed to download %s: larger than the %d MB limit", name, limit>>20)
	}
	return data, nil
}

// verifyChecksum checks data against the SHA-256 listed for name in sums, a
// sha256sum(1)-style list ("<hex digest>  <file name>" per line; a leading "*"
// on the name marks binary mode and is ignored).
func verifyChecksum(name string, data, sums []byte) error {
	want := ""
	for line := range strings.SplitSeq(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			want = fields[0]
			break
		}
	}
	if want == "" {
		return fmt.Errorf("cannot verify the update package: %s lists no checksum for %s", checksumsAsset, name)
	}

	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); !strings.EqualFold(got, want) {
		return fmt.Errorf("update package %s is corrupted or was tampered with: SHA-256 is %s, expected %s", name, got, want)
	}
	return nil
}

// binaryFromTarGz returns the contents of the first regular file in the tar.gz
// (the archive contains a single binary).
func binaryFromTarGz(data []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("failed to decompress the update package: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("failed to decompress the update package: %w", err)
		}
		if hdr.Typeflag == tar.TypeReg {
			return io.ReadAll(tr)
		}
	}
	return nil, fmt.Errorf("no executable found in the update package")
}

// binaryFromZip returns the contents of the first .exe file in the zip.
func binaryFromZip(data []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("failed to decompress the update package: %w", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("failed to decompress the update package: %w", err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, fmt.Errorf("failed to read the update package: %w", err)
		}
		return b, nil
	}
	return nil, fmt.Errorf("no executable found in the update package")
}
