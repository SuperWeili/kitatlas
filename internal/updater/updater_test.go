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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.5.0", "0.5.0", 0},
		{"v0.5.0", "0.5.0", 0},
		{"0.5.0-dev", "0.5.0", -1},
		{"0.5.0", "0.5.1", -1},
		{"0.5.1", "0.5.0", 1},
		{"0.4.9", "0.5.0", -1},
		{"1.0.0", "0.9.9", 1},
	}
	for _, tc := range cases {
		if got := CompareVersions(tc.a, tc.b); got != tc.want {
			t.Fatalf("CompareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func makeZipArchive(t *testing.T, name string, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTarGzArchive(t *testing.T, name string, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestCheckAndApplyUpdateZipAndTarGz(t *testing.T) {
	newPayload := []byte("kitatlas-binary-v0.6.0")
	zipBytes := makeZipArchive(t, "kitatlas.exe", newPayload)
	tgzBytes := makeTarGzArchive(t, "kitatlas", newPayload)

	zipSum := sha256.Sum256(zipBytes)
	tgzSum := sha256.Sum256(tgzBytes)
	checksums := fmt.Sprintf("%s  kitatlas_0.6.0_windows_amd64.zip\n%s  kitatlas_0.6.0_linux_amd64.tar.gz\n",
		hex.EncodeToString(zipSum[:]), hex.EncodeToString(tgzSum[:]))

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/SuperWeili/kitatlas/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v0.6.0",
				"html_url":     "https://github.com/SuperWeili/kitatlas/releases/tag/v0.6.0",
				"published_at": "2026-12-12T08:00:00Z",
				"body":         "Release notes",
				"assets": []map[string]string{
					{"name": "kitatlas_0.6.0_windows_amd64.zip", "browser_download_url": srv.URL + "/dl/win.zip"},
					{"name": "kitatlas_0.6.0_linux_amd64.tar.gz", "browser_download_url": srv.URL + "/dl/lin.tar.gz"},
					{"name": "checksums.txt", "browser_download_url": srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/win.zip":
			_, _ = w.Write(zipBytes)
		case "/dl/lin.tar.gz":
			_, _ = w.Write(tgzBytes)
		case "/dl/checksums.txt":
			_, _ = w.Write([]byte(checksums))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Windows zip extraction & atomic replace
	winBin := filepath.Join(t.TempDir(), "kitatlas.exe")
	_ = os.WriteFile(winBin, []byte("old"), 0o644)
	resWin, err := ApplyUpdate(context.Background(), Options{
		CurrentVersion:     "0.5.0",
		APIBaseURL:         srv.URL,
		BinaryPath:         winBin,
		GOOS:               "windows",
		GOARCH:             "amd64",
		AllowInsecureLocal: true,
	})
	if err != nil || !resWin.Updated || resWin.NewVersion != "0.6.0" {
		t.Fatalf("Windows ApplyUpdate failed: res=%+v err=%v", resWin, err)
	}
	gotWin, _ := os.ReadFile(winBin)
	if !bytes.Equal(gotWin, newPayload) {
		t.Fatalf("unexpected replaced Windows binary: %q", string(gotWin))
	}

	// 2. Linux tar.gz extraction & atomic replace
	linBin := filepath.Join(t.TempDir(), "kitatlas")
	_ = os.WriteFile(linBin, []byte("old"), 0o755)
	resLin, err := ApplyUpdate(context.Background(), Options{
		CurrentVersion:     "0.5.0",
		APIBaseURL:         srv.URL,
		BinaryPath:         linBin,
		GOOS:               "linux",
		GOARCH:             "amd64",
		AllowInsecureLocal: true,
	})
	if err != nil || !resLin.Updated || resLin.NewVersion != "0.6.0" {
		t.Fatalf("Linux ApplyUpdate failed: res=%+v err=%v", resLin, err)
	}
	gotLin, _ := os.ReadFile(linBin)
	if !bytes.Equal(gotLin, newPayload) {
		t.Fatalf("unexpected replaced Linux binary: %q", string(gotLin))
	}
}

func TestApplyUpdateRejectsSHA256Mismatch(t *testing.T) {
	zipBytes := makeZipArchive(t, "kitatlas.exe", []byte("tampered"))
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/SuperWeili/kitatlas/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v0.6.0",
				"assets": []map[string]string{
					{"name": "kitatlas_0.6.0_windows_amd64.zip", "browser_download_url": srv.URL + "/dl/win.zip"},
					{"name": "checksums.txt", "browser_download_url": srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/win.zip":
			_, _ = w.Write(zipBytes)
		case "/dl/checksums.txt":
			_, _ = w.Write([]byte("0000000000000000000000000000000000000000000000000000000000000000  kitatlas_0.6.0_windows_amd64.zip\n"))
		}
	}))
	defer srv.Close()

	origBin := filepath.Join(t.TempDir(), "kitatlas.exe")
	_ = os.WriteFile(origBin, []byte("original-safe"), 0o644)
	_, err := ApplyUpdate(context.Background(), Options{
		CurrentVersion:     "0.5.0",
		APIBaseURL:         srv.URL,
		BinaryPath:         origBin,
		GOOS:               "windows",
		GOARCH:             "amd64",
		AllowInsecureLocal: true,
	})
	if err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected SHA-256 mismatch error, got %v", err)
	}
	got, _ := os.ReadFile(origBin)
	if string(got) != "original-safe" {
		t.Fatalf("original binary must remain untouched on checksum failure, got %q", string(got))
	}
}
