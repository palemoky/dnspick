package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIsNewer(t *testing.T) {
	tests := []struct {
		current, latest string
		want            bool
	}{
		{"v1.0.0", "v1.0.1", true},
		{"v1.0.0", "v2.0.0", true},
		{"v1.0.1", "v1.0.0", false},
		{"v1.0.0", "v1.0.0", false},
		// Non-semver current (e.g. "dev") → always treat as needing update.
		{"dev", "v1.0.0", true},
		{"", "v1.0.0", true},
		{"dirty-abc123", "v1.0.0", true},
	}
	for _, tt := range tests {
		if got := isNewer(tt.current, tt.latest); got != tt.want {
			t.Errorf("isNewer(%q, %q) = %v, want %v", tt.current, tt.latest, got, tt.want)
		}
	}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// tarGz builds a tar.gz holding a directory entry followed by one file, the
// shape of a release archive.
func tarGz(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "dir/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipOf(t *testing.T, name string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if _, err := zw.Create("dir/"); err != nil {
		t.Fatal(err)
	}
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBinaryFromArchive(t *testing.T) {
	want := []byte("\x7fELF pretend binary")

	t.Run("tar.gz", func(t *testing.T) {
		got, err := binaryFromTarGz(tarGz(t, "dnspick-linux-amd64", want))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("zip", func(t *testing.T) {
		got, err := binaryFromZip(zipOf(t, "dnspick-windows-amd64.exe", want))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("garbage tar.gz", func(t *testing.T) {
		if _, err := binaryFromTarGz([]byte("not an archive")); err == nil {
			t.Error("expected an error")
		}
	})
	t.Run("garbage zip", func(t *testing.T) {
		if _, err := binaryFromZip([]byte("not an archive")); err == nil {
			t.Error("expected an error")
		}
	})
}

func TestVerifyChecksum(t *testing.T) {
	data := []byte("archive bytes")
	good := sha256Hex(data)
	other := sha256Hex([]byte("something else"))
	const name = "dnspick-linux-amd64.tar.gz"

	tests := []struct {
		label   string
		sums    string
		wantErr string // substring; "" means the archive must verify
	}{
		{"listed and matching", good + "  " + name + "\n", ""},
		{"binary-mode marker", good + " *" + name + "\n", ""},
		{"upper-case digest", strings.ToUpper(good) + "  " + name + "\n", ""},
		{"CRLF line endings", good + "  " + name + "\r\n", ""},
		{"among other assets", other + "  dnspick-darwin-arm64.tar.gz\n" + good + "  " + name + "\n", ""},
		{"digest mismatch", other + "  " + name + "\n", "tampered"},
		{"not listed", good + "  dnspick-darwin-arm64.tar.gz\n", "no checksum"},
		// A name that merely ends with ours must not vouch for our archive.
		{"suffix of another name", good + "  evil-" + name + "\n", "no checksum"},
		{"empty list", "", "no checksum"},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			err := verifyChecksum(name, data, []byte(tt.sums))
			switch {
			case tt.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tt.wantErr != "" && err == nil:
				t.Fatal("expected an error, archive was accepted")
			case tt.wantErr != "" && !strings.Contains(err.Error(), tt.wantErr):
				t.Fatalf("error %q does not mention %q", err, tt.wantErr)
			}
		})
	}
}

// fakeRelease serves the assets of a single release the way GitHub does.
// A nil body means the asset does not exist (404).
func fakeRelease(t *testing.T, tag string, assets map[string][]byte) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := fmt.Sprintf("/%s/%s/releases/download/%s/", owner, repo, tag)
		body, ok := assets[strings.TrimPrefix(r.URL.Path, prefix)]
		if !strings.HasPrefix(r.URL.Path, prefix) || !ok || body == nil {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	t.Cleanup(srv.Close)

	old := downloadBaseURL
	downloadBaseURL = srv.URL
	t.Cleanup(func() { downloadBaseURL = old })
}

// archiveForPlatform builds the archive the updater will ask for on the
// platform running the test.
func archiveForPlatform(t *testing.T, binary []byte) (name string, archive []byte) {
	t.Helper()
	name, isZip := assetName()
	if isZip {
		return name, zipOf(t, "dnspick.exe", binary)
	}
	return name, tarGz(t, "dnspick", binary)
}

func TestDownloadBinary(t *testing.T) {
	const tag = "v9.9.9"
	binary := []byte("the new dnspick")
	name, archive := archiveForPlatform(t, binary)
	sums := []byte(sha256Hex(archive) + "  " + name + "\n")

	t.Run("verified archive is extracted", func(t *testing.T) {
		fakeRelease(t, tag, map[string][]byte{name: archive, checksumsAsset: sums})
		got, err := downloadBinary(context.Background(), tag)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, binary) {
			t.Errorf("got %q, want %q", got, binary)
		}
	})

	t.Run("tampered archive is refused", func(t *testing.T) {
		_, evil := archiveForPlatform(t, []byte("something malicious"))
		fakeRelease(t, tag, map[string][]byte{name: evil, checksumsAsset: sums})
		if _, err := downloadBinary(context.Background(), tag); err == nil || !strings.Contains(err.Error(), "tampered") {
			t.Fatalf("expected a checksum mismatch, got %v", err)
		}
	})

	t.Run("release without checksums is refused", func(t *testing.T) {
		fakeRelease(t, tag, map[string][]byte{name: archive})
		if _, err := downloadBinary(context.Background(), tag); err == nil || !strings.Contains(err.Error(), "cannot verify") {
			t.Fatalf("expected a verification error, got %v", err)
		}
	})

	t.Run("archive missing from the checksum list is refused", func(t *testing.T) {
		fakeRelease(t, tag, map[string][]byte{name: archive, checksumsAsset: []byte(sha256Hex(archive) + "  other.tar.gz\n")})
		if _, err := downloadBinary(context.Background(), tag); err == nil || !strings.Contains(err.Error(), "no checksum") {
			t.Fatalf("expected a verification error, got %v", err)
		}
	})

	t.Run("missing archive", func(t *testing.T) {
		fakeRelease(t, tag, map[string][]byte{checksumsAsset: sums})
		if _, err := downloadBinary(context.Background(), tag); err == nil {
			t.Fatal("expected an error")
		}
	})
}

func TestFetchAssetRejectsOversizedBody(t *testing.T) {
	const tag = "v9.9.9"
	fakeRelease(t, tag, map[string][]byte{"big": bytes.Repeat([]byte("x"), 2<<20)})
	if _, err := fetchAsset(context.Background(), tag, "big", 1<<20); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected a size-limit error, got %v", err)
	}
	if got, err := fetchAsset(context.Background(), tag, "big", 2<<20); err != nil || len(got) != 2<<20 {
		t.Fatalf("a body exactly at the limit must be accepted: len=%d err=%v", len(got), err)
	}
}

func TestCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != fmt.Sprintf("/repos/%s/%s/releases/latest", owner, repo) {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"tag_name":"v2.0.0","html_url":"https://example.test/v2.0.0"}`)
	}))
	defer srv.Close()
	old := apiBaseURL
	apiBaseURL = srv.URL
	defer func() { apiBaseURL = old }()

	for _, tt := range []struct {
		current string
		want    bool
	}{{"v1.9.9", true}, {"v2.0.0", false}, {"v2.0.1", false}} {
		res, err := Check(context.Background(), tt.current)
		if err != nil {
			t.Fatal(err)
		}
		if res.Latest != "v2.0.0" || res.HasUpdate != tt.want || res.URL != "https://example.test/v2.0.0" {
			t.Errorf("Check(%q) = %+v, want HasUpdate=%v for v2.0.0", tt.current, *res, tt.want)
		}
	}
}
