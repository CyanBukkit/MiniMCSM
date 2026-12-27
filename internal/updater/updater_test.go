//go:build linux

package updater

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestManifestSources(t *testing.T) {
	t.Setenv("MINIMCSM_SOURCE", "")
	t.Setenv("MINIMCSM_MANIFEST_URL", "")
	for _, source := range []string{"", "gitee", "github"} {
		want := DefaultManifestURL
		if source == "github" {
			want = GitHubManifestURL
		}
		got, err := ManifestURLForSource(source)
		if err != nil || got != want {
			t.Fatalf("source %s: %s, %v", source, got, err)
		}
	}
	t.Setenv("MINIMCSM_SOURCE", "github")
	if got, _ := ManifestURLForSource(""); got != GitHubManifestURL {
		t.Fatal(got)
	}
	t.Setenv("MINIMCSM_MANIFEST_URL", "http://localhost/custom/version.json")
	if got, _ := ManifestURLForSource(""); got != "http://localhost/custom/version.json" {
		t.Fatal(got)
	}
	if got, _ := ManifestURLForSource("gitee"); got != DefaultManifestURL {
		t.Fatal(got)
	}
	if _, err := ManifestURLForSource("unknown"); err == nil {
		t.Fatal("invalid source accepted")
	}
}

func TestDownloadFromManifestAndVerify(t *testing.T) {
	content := []byte("test release bytes")
	hash := fmt.Sprintf("%x", sha256.Sum256(content))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dist/version.json":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, `{"version":"1.3.3","binaries":{"linux-amd64":{"file":"minimcsm-linux-amd64","sha256":"%s"}}}`, hash)
		case "/dist/minimcsm-linux-amd64":
			_, _ = w.Write(content)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	url := s.URL + "/dist/version.json"
	m, err := FetchManifest(url)
	if err != nil {
		t.Fatal(err)
	}
	e := m.Binaries["linux-amd64"]
	path, err := DownloadAndVerify(BinaryURL(url, e.File), e.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(path)
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(content) {
		t.Fatalf("download: %q, %v", got, err)
	}
	if path, err := DownloadAndVerify(BinaryURL(url, e.File), "invalid"); err == nil || path != "" {
		t.Fatal("checksum mismatch accepted")
	}
}
