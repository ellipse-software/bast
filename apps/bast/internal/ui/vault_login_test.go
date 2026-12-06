package ui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"bast/internal/vault"
)

func TestVaultPassphraseFormDistinguishesExisting(t *testing.T) {
	m := testApp(t)
	hosted := vault.Session{Email: "you@example.com", Token: "tok", UserID: "uid", DeviceID: "dev", APIBase: "https://example"}
	m.openVaultPassphraseForm(hosted, true)
	if m.form == nil || m.form.title != "Vault: existing passphrase" {
		t.Fatalf("form = %#v", m.form)
	}
	if m.form.fieldByLabel("Confirm") != nil {
		t.Fatal("existing account asks for confirmation")
	}
	pass := m.form.fieldByLabel("Passphrase")
	if pass == nil || !strings.Contains(pass.description, "already has a vault") || pass.placeholder != "existing passphrase" {
		t.Fatalf("passphrase field = %#v", pass)
	}
	view := m.render()
	if !strings.Contains(view, "Vault: existing passphrase") || !strings.Contains(view, "already has a vault") {
		t.Fatalf("existing vault view:\n%s", view)
	}
	if strings.Contains(view, "Re-enter the new passphrase") || strings.Contains(view, "0600") {
		t.Fatalf("existing vault view looks like a new passphrase:\n%s", view)
	}

	m.openVaultPassphraseForm(hosted, false)
	if m.form.title != "Vault: new passphrase" {
		t.Fatalf("title = %q", m.form.title)
	}
	confirm := m.form.fieldByLabel("Confirm")
	if confirm == nil || !strings.Contains(confirm.description, "new passphrase") {
		t.Fatalf("confirm = %#v", confirm)
	}
	if desc := m.form.fieldByLabel("Passphrase").description; !strings.Contains(desc, "no vault yet") || !strings.Contains(desc, "account") {
		t.Fatalf("description = %q", desc)
	}
	view = m.render()
	if !strings.Contains(view, "Vault: new passphrase") || !strings.Contains(view, "Choose a passphrase") {
		t.Fatalf("new vault view:\n%s", view)
	}

	m.openVaultPassphraseForm(vault.Session{Backend: "webdav", WebDAV: &vault.WebDAVConfig{URL: "https://dav.example/bast/"}}, true)
	if desc := m.form.fieldByLabel("Passphrase").description; !strings.Contains(desc, "directory") || strings.Contains(desc, "account") {
		t.Fatalf("description = %q", desc)
	}
}

func TestVaultProbeSelectsPassphraseForm(t *testing.T) {
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/vault" {
			http.NotFound(w, r)
			return
		}
		if body == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", `"rev"`)
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	session := vault.Session{Email: "you@example.com", Token: "tok", UserID: "uid", DeviceID: "dev", APIBase: server.URL}

	m := testApp(t)
	m.section = vaultSection
	m.beginVaultBusy("Checking vault…")
	msg := m.probeVaultCmd(session)()
	next, _ := m.Update(msg)
	app := next.(*App)
	if app.form == nil || app.form.title != "Vault: new passphrase" || app.form.fieldByLabel("Confirm") == nil {
		t.Fatalf("empty vault form = %#v", app.form)
	}
	if app.statusError {
		t.Fatal("empty vault lookup opened the error screen")
	}

	body = []byte(`{"ciphertext":"present"}`)
	m = testApp(t)
	m.section = vaultSection
	m.beginVaultBusy("Checking vault…")
	msg = m.probeVaultCmd(session)()
	next, _ = m.Update(msg)
	app = next.(*App)
	if app.form == nil || app.form.title != "Vault: existing passphrase" || app.form.fieldByLabel("Confirm") != nil {
		t.Fatalf("existing vault form = %#v", app.form)
	}
	view := app.render()
	if !strings.Contains(view, "already has a vault") {
		t.Fatalf("probe view:\n%s", view)
	}
}

func TestVaultProbeFailureDoesNotGuessNew(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)
	m := testApp(t)
	m.section = vaultSection
	m.beginVaultBusy("Checking vault…")
	session := vault.Session{Email: "you@example.com", Token: "tok", APIBase: server.URL}
	next, _ := m.Update(m.probeVaultCmd(session)())
	app := next.(*App)
	if app.form != nil || !app.statusError {
		t.Fatalf("lookup failure form=%v error=%v status=%q", app.form != nil, app.statusError, app.status)
	}
	if _, err := os.Stat(app.vaultSessionPath()); !os.IsNotExist(err) {
		t.Fatal("failed lookup saved a session")
	}
}

func TestVaultWebDAVProbeFailureReopensCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)
	m := testApp(t)
	m.section = vaultSection
	m.beginVaultBusy("Checking vault…")
	session := vault.Session{Backend: "webdav", WebDAV: &vault.WebDAVConfig{
		URL: server.URL + "/", Username: "alice", Password: "app-password",
	}}
	next, _ := m.Update(m.probeVaultCmd(session)())
	app := next.(*App)
	if app.statusError || app.form == nil || app.form.action != "vault_webdav" {
		t.Fatalf("error screen=%v form=%v", app.statusError, app.form)
	}
	if app.form.fieldByLabel("Passphrase") != nil {
		t.Fatal("probe failure asked for a passphrase")
	}
	if app.form.validationError == "" {
		t.Fatal("probe failure did not keep the error on the form")
	}
	password := app.form.fieldByLabel("Password")
	if app.form.input.Value() != session.WebDAV.URL || password == nil || password.value != "app-password" {
		t.Fatal("probe failure dropped the WebDAV credentials")
	}
	if _, err := os.Stat(app.vaultSessionPath()); !os.IsNotExist(err) {
		t.Fatal("failed WebDAV check saved a session")
	}
}

func TestExistingVaultWrongPassphraseReopensForm(t *testing.T) {
	blob, err := vault.Encrypt(vault.Document{}, "correct-secret")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("wrong passphrase issued %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("ETag", `"rev"`)
		_, _ = w.Write(blob)
	}))
	t.Cleanup(server.Close)

	m := testApp(t)
	m.section = vaultSection
	session := vault.Session{Email: "you@example.com", Token: "tok", UserID: "uid", DeviceID: "dev", APIBase: server.URL}
	msg := m.vaultCompleteLink(session, "wrong-secret", true)
	pull, ok := msg.(vaultPullMsg)
	if !ok || pull.err == nil || pull.retrySession == nil || !pull.retryExisting || !pull.badPassphrase {
		t.Fatalf("link = %#v", msg)
	}
	if pull.err.Error() != vault.PassphraseRejected {
		t.Fatalf("err = %v", pull.err)
	}
	if pull.session != nil || pull.passphrase != "" {
		t.Fatal("wrong passphrase was returned for storage")
	}
	next, _ := m.Update(pull)
	app := next.(*App)
	if app.statusError || app.form == nil {
		t.Fatalf("error screen=%v form=%v status=%q", app.statusError, app.form != nil, app.status)
	}
	if app.form.title != "Vault: existing passphrase" || app.form.fieldByLabel("Confirm") != nil {
		t.Fatalf("form = %#v", app.form)
	}
	if app.form.validationError != vault.PassphraseRejected {
		t.Fatalf("validation = %q", app.form.validationError)
	}
	view := app.render()
	if !strings.Contains(view, vault.PassphraseRejected) || !strings.Contains(view, "already has a vault") {
		t.Fatalf("view:\n%s", view)
	}
	if _, err := os.Stat(app.vaultSessionPath()); !os.IsNotExist(err) {
		t.Fatal("wrong passphrase saved a session")
	}
	if _, err := os.Stat(app.vaultPassphrasePath()); !os.IsNotExist(err) {
		t.Fatal("wrong passphrase was stored")
	}
}
