package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"bast/internal/metadata"
	"bast/internal/openssh"
	"bast/internal/paths"
	"bast/internal/vault"
)

func vaultDAVServer(t *testing.T) *vault.WebDAVConfig {
	t.Helper()
	var mu sync.Mutex
	files := make(map[string][]byte)
	revisions := make(map[string]string)
	counter := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		user, password, ok := r.BasicAuth()
		if !ok || user != "alice" || password != "app-password" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, exists := files[r.URL.Path]
		switch r.Method {
		case http.MethodGet:
			if !exists {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("ETag", revisions[r.URL.Path])
			w.Write(body)
		case http.MethodPut:
			if (r.Header.Get("If-None-Match") == "*" && exists) ||
				(r.Header.Get("If-Match") != "" && r.Header.Get("If-Match") != revisions[r.URL.Path]) {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			files[r.URL.Path], _ = io.ReadAll(r.Body)
			counter++
			revisions[r.URL.Path] = fmt.Sprintf(`"r%d"`, counter)
			w.Header().Set("ETag", revisions[r.URL.Path])
			w.WriteHeader(http.StatusCreated)
		case http.MethodDelete:
			delete(files, r.URL.Path)
			delete(revisions, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)
	return &vault.WebDAVConfig{URL: server.URL + "/", Username: "alice", Password: "app-password"}
}

func webDAVRunner(t *testing.T) (*Runner, *bytes.Buffer) {
	t.Helper()
	var out, stderr bytes.Buffer
	p := paths.ForHome(t.TempDir())
	r, err := New(p, openssh.Default(), strings.NewReader(""), &out, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	r.store, err = metadata.Open(p.StateFile)
	if err != nil {
		t.Fatal(err)
	}
	return r, &out
}

func testWebDAVLifecycle(t *testing.T, cfg *vault.WebDAVConfig) {
	t.Helper()
	t.Setenv("BAST_NO_TELEMETRY", "1")
	t.Setenv("BAST_VAULT_API", "https://unused-api.example.invalid")
	a, _ := webDAVRunner(t)
	b, outputB := webDAVRunner(t)
	client := vault.ClientForSession(vault.Session{Backend: "webdav", WebDAV: cfg})
	if err := client.CheckWebDAV(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := a.hostAdd([]string{"Alpha", "--hostname", "alpha.example"}); err != nil {
		t.Fatal(err)
	}
	session := vault.Session{Backend: "webdav", WebDAV: cfg}
	if err := a.vaultLink(session, "encryption-secret", "merge"); err != nil {
		t.Fatal(err)
	}
	if err := b.vaultLink(session, "encryption-secret", "merge"); err != nil {
		t.Fatal(err)
	}
	managed, err := os.ReadFile(b.Paths.ManagedConfig)
	if err != nil || !bytes.Contains(managed, []byte("alpha.example")) {
		t.Fatalf("second device did not receive host: %s, %v", managed, err)
	}
	if err := b.hostAdd([]string{"Beta", "--hostname", "beta.example"}); err != nil {
		t.Fatal(err)
	}
	if err := b.vaultPush(nil); err != nil {
		t.Fatal(err)
	}
	if err := a.vaultPull(nil); err != nil {
		t.Fatal(err)
	}
	managed, err = os.ReadFile(a.Paths.ManagedConfig)
	if err != nil || !bytes.Contains(managed, []byte("beta.example")) || !bytes.Contains(managed, []byte("alpha.example")) {
		t.Fatalf("first device did not merge both hosts: %s, %v", managed, err)
	}
	remote, err := client.GetVault(context.Background(), "")
	if err != nil || bytes.Contains(remote.Ciphertext, []byte("alpha.example")) || bytes.Contains(remote.Ciphertext, []byte(cfg.Password)) {
		t.Fatalf("remote ciphertext or transport failed: %v", err)
	}
	outputB.Reset()
	b.JSON = true
	if err := b.vaultStatus(nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outputB.String(), `"backend":"webdav"`) || strings.Contains(outputB.String(), cfg.Password) || strings.Contains(outputB.String(), `"apiBase"`) {
		t.Fatal("status omitted backend, exposed credentials, or reported an API base")
	}
	beforeLogout, err := client.GetVault(context.Background(), "")
	if err != nil || len(beforeLogout.Ciphertext) == 0 {
		t.Fatalf("vault missing before logout: %+v, %v", beforeLogout.Meta, err)
	}
	if err := b.vaultLogout(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(vault.SessionPath(b.Paths.StateFile)); !os.IsNotExist(err) {
		t.Fatalf("logout kept session: %v", err)
	}
	if _, err := os.Stat(vault.PassphrasePath(b.Paths.StateFile)); !os.IsNotExist(err) {
		t.Fatalf("logout kept passphrase: %v", err)
	}
	afterLogout, err := client.GetVault(context.Background(), "")
	if err != nil || !bytes.Equal(afterLogout.Ciphertext, beforeLogout.Ciphertext) {
		t.Fatalf("logout damaged shared vault: %v", err)
	}
	// A remote deletion must not silently recreate a vault on the next push.
	request, err := http.NewRequest(http.MethodDelete, strings.TrimRight(cfg.URL, "/")+"/bast-vault.json", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.SetBasicAuth(cfg.Username, cfg.Password)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent && response.StatusCode != http.StatusOK {
		t.Fatalf("test cleanup returned HTTP %d", response.StatusCode)
	}
	if err := a.vaultPush(nil); err == nil || !strings.Contains(err.Error(), "remote vault missing") {
		t.Fatalf("push recreated deleted remote: %v", err)
	}
	// Credentials live beside state, never in the metadata or encrypted document.
	state, err := os.ReadFile(filepath.Clean(a.Paths.StateFile))
	if err != nil || bytes.Contains(state, []byte(cfg.Password)) {
		t.Fatalf("credentials leaked into metadata: %v", err)
	}
}

func TestVaultWebDAVLifecycle(t *testing.T) {
	testWebDAVLifecycle(t, vaultDAVServer(t))
}

// Run only against a dedicated empty directory; this test creates a shared vault.
func TestVaultWebDAVLiveLifecycle(t *testing.T) {
	directory := os.Getenv("BAST_WEBDAV_TEST_URL")
	if directory == "" {
		t.Skip("set BAST_WEBDAV_TEST_URL, BAST_WEBDAV_TEST_USERNAME and BAST_WEBDAV_TEST_PASSWORD for a dedicated WebDAV test directory")
	}
	testWebDAVLifecycle(t, &vault.WebDAVConfig{
		URL: directory, Username: os.Getenv("BAST_WEBDAV_TEST_USERNAME"), Password: os.Getenv("BAST_WEBDAV_TEST_PASSWORD"),
	})
}

func TestVaultWebDAVLinkKeepsAPIPreference(t *testing.T) {
	cfg := vaultDAVServer(t)
	r, _ := webDAVRunner(t)
	if err := vault.SaveSession(r.vaultSessionPath(), vault.Session{APIBase: "https://self.example"}); err != nil {
		t.Fatal(err)
	}
	if err := r.vaultLink(vault.Session{Backend: "webdav", WebDAV: cfg}, "encryption-secret", "merge"); err != nil {
		t.Fatal(err)
	}
	loaded, err := vault.LoadSession(r.vaultSessionPath())
	if err != nil || loaded.Backend != "webdav" || loaded.APIBase != "https://self.example" || loaded.WebDAV == nil {
		t.Fatalf("session = %+v, %v", loaded, err)
	}
}

func TestVaultAPIStatusKeepsEmail(t *testing.T) {
	r, out := webDAVRunner(t)
	session := vault.Session{Email: "ada@example.com", Token: "tok", APIBase: "https://vault.example"}
	if err := vault.SaveSession(r.vaultSessionPath(), session); err != nil {
		t.Fatal(err)
	}
	if err := r.vaultStatus(nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ada@example.com") || !strings.Contains(out.String(), "https://vault.example") {
		t.Fatalf("status = %s", out.String())
	}
}

func TestVaultLinkUsesSessionAPIInsteadOfEnv(t *testing.T) {
	var envHits, apiHits atomic.Int32
	handler := func(hits *atomic.Int32) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch r.Method {
			case http.MethodGet:
				w.WriteHeader(http.StatusNotFound)
			case http.MethodPut:
				w.Header().Set("ETag", `"rev1"`)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"revision":"rev1"}`))
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		})
	}
	envSrv := httptest.NewServer(handler(&envHits))
	t.Cleanup(envSrv.Close)
	apiSrv := httptest.NewServer(handler(&apiHits))
	t.Cleanup(apiSrv.Close)
	t.Setenv("BAST_VAULT_API", envSrv.URL)
	r, _ := webDAVRunner(t)
	session := vault.Session{Email: "ada@example.com", Token: "tok", APIBase: apiSrv.URL}
	if err := r.vaultLink(session, "encryption-secret", "merge"); err != nil {
		t.Fatal(err)
	}
	if envHits.Load() != 0 || apiHits.Load() == 0 {
		t.Fatalf("env hits=%d api hits=%d", envHits.Load(), apiHits.Load())
	}
}

func TestVaultLinkWrongPassphraseDoesNotSave(t *testing.T) {
	t.Setenv("BAST_NO_TELEMETRY", "1")
	t.Setenv("BAST_VAULT_API", "https://unused-api.example.invalid")
	cfg := vaultDAVServer(t)
	session := vault.Session{Backend: "webdav", WebDAV: cfg}
	owner, _ := webDAVRunner(t)
	if err := owner.vaultLink(session, "encryption-secret", "merge"); err != nil {
		t.Fatal(err)
	}
	other, _ := webDAVRunner(t)
	err := other.vaultLink(session, "wrong-secret", "merge")
	if err == nil || err.Error() != vault.PassphraseRejected {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(vault.SessionPath(other.Paths.StateFile)); !os.IsNotExist(statErr) {
		t.Fatal("wrong passphrase saved a session")
	}
	if _, statErr := os.Stat(vault.PassphrasePath(other.Paths.StateFile)); !os.IsNotExist(statErr) {
		t.Fatal("wrong passphrase was stored")
	}
	again, _ := webDAVRunner(t)
	if err := again.vaultLink(session, "encryption-secret", "merge"); err != nil {
		t.Fatalf("original vault no longer opens: %v", err)
	}
}

func TestVaultWebDAVFlagsAndHelp(t *testing.T) {
	r, _ := webDAVRunner(t)
	for _, args := range [][]string{
		{"--webdav", "https://dav.example.com", "--email", "alice@example.com"},
		{"--webdav", "https://dav.example.com", "--api", "https://api.example.com"},
		{"--webdav", "https://dav.example.com", "--accept-terms"},
		{"--username", "alice"},
	} {
		if err := r.vaultLogin(args); err == nil {
			t.Fatalf("invalid flags accepted: %v", args)
		}
	}
	if usage := commandUsage("vault", "login"); !strings.Contains(usage, "--webdav") {
		t.Fatalf("help missing WebDAV: %s", usage)
	}
}
