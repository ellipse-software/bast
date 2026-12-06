package vault

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLoginPromptCopy(t *testing.T) {
	existing := LoginPrompt{Existing: true}
	if existing.Title() != "Vault: existing passphrase" {
		t.Fatalf("title = %q", existing.Title())
	}
	if !strings.Contains(existing.Detail(), "already has a vault") || !strings.Contains(existing.Detail(), "account") {
		t.Fatalf("detail = %q", existing.Detail())
	}
	if existing.CLIPrompt() != "Existing vault. Enter the passphrase you already use" {
		t.Fatalf("cli = %q", existing.CLIPrompt())
	}
	if existing.Placeholder() != "existing passphrase" {
		t.Fatalf("placeholder = %q", existing.Placeholder())
	}

	fresh := LoginPrompt{}
	if fresh.Title() != "Vault: new passphrase" {
		t.Fatalf("title = %q", fresh.Title())
	}
	if !strings.Contains(fresh.Detail(), "no vault yet") || !strings.Contains(fresh.Detail(), "Choose a passphrase") {
		t.Fatalf("detail = %q", fresh.Detail())
	}
	if fresh.CLIPrompt() != "New vault. Choose a passphrase you will need on every computer" {
		t.Fatalf("cli = %q", fresh.CLIPrompt())
	}
	if fresh.ConfirmCLI() != "Confirm the new passphrase" || fresh.ConfirmDetail() != "Re-enter the new passphrase" {
		t.Fatalf("confirm = %q / %q", fresh.ConfirmCLI(), fresh.ConfirmDetail())
	}

	directory := LoginPrompt{Existing: true, Directory: true}
	if !strings.Contains(directory.Detail(), "directory") || strings.Contains(directory.Detail(), "account") {
		t.Fatalf("detail = %q", directory.Detail())
	}
	if directory.CLIPrompt() != "Existing vault in this directory. Enter the passphrase you already use" {
		t.Fatalf("cli = %q", directory.CLIPrompt())
	}
	for _, text := range []string{existing.Detail(), fresh.Detail(), directory.Detail(), existing.CLIPrompt(), fresh.CLIPrompt()} {
		if strings.Contains(text, "—") || strings.Contains(text, "0600") {
			t.Fatalf("prompt copy should stay a decision, not a mode hint: %q", text)
		}
	}
}

func TestRemoteHasVault(t *testing.T) {
	var status int
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/vault" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		if status != 0 {
			w.WriteHeader(status)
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
	client := &Client{BaseURL: server.URL, Token: "tok"}

	body = nil
	exists, err := RemoteHasVault(context.Background(), client)
	if err != nil || exists {
		t.Fatalf("missing vault = %v, %v", exists, err)
	}
	body = []byte(`{"vault":true}`)
	exists, err = RemoteHasVault(context.Background(), client)
	if err != nil || !exists {
		t.Fatalf("existing vault = %v, %v", exists, err)
	}
	status = http.StatusBadGateway
	exists, err = RemoteHasVault(context.Background(), client)
	if err == nil || exists {
		t.Fatalf("lookup failure = %v, %v", exists, err)
	}
}
