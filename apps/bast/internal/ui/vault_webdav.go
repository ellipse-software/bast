package ui

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"bast/internal/vault"
)

func (m *App) openVaultWebDAVForm() {
	m.openForm("Vault: link WebDAV", "vault_webdav", []field{
		{label: "Directory URL", description: "Existing HTTPS WebDAV directory; stores bast-vault.json", placeholder: "https://dav.example.com/bast/"},
		{label: "Username", description: "WebDAV account username"},
		{label: "Password", description: "WebDAV password or app password; stored only on this machine", secret: true},
	})
}

func (m *App) webDAVCredentials() (vault.Session, error) {
	if m.form == nil {
		return vault.Session{}, errors.New("WebDAV form is closed")
	}
	cfg := &vault.WebDAVConfig{
		URL:      strings.TrimSpace(m.formValue("Directory URL")),
		Username: strings.TrimSpace(m.formValue("Username")),
		Password: m.formValue("Password"),
	}
	if err := cfg.Validate(); err != nil {
		return vault.Session{}, err
	}
	return vault.Session{Backend: "webdav", WebDAV: cfg}, nil
}

func (m *App) reopenVaultWebDAVForm(session vault.Session, validation string) {
	m.openVaultWebDAVForm()
	if m.form == nil || session.WebDAV == nil {
		return
	}
	for _, item := range []struct{ label, value string }{
		{"Directory URL", session.WebDAV.URL},
		{"Username", session.WebDAV.Username},
		{"Password", session.WebDAV.Password},
	} {
		if f := m.form.fieldByLabel(item.label); f != nil {
			f.value = item.value
		}
	}
	m.focusFormField()
	m.form.validationError = validation
}

func (m *App) probeVaultCmd(session vault.Session) tea.Cmd {
	session = normalizeLoginSession(session)
	opGen := m.vaultOpGen
	parent := m.vaultOpCtx
	if parent == nil {
		parent = context.Background()
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, 60*time.Second)
		defer cancel()
		client := vault.ClientForLogin(session)
		if session.Backend == "webdav" {
			if err := client.CheckWebDAV(ctx); err != nil {
				if parent.Err() != nil {
					return vaultProbeMsg{opGen: opGen}
				}
				return vaultProbeMsg{session: session, err: err, opGen: opGen}
			}
		}
		if parent.Err() != nil {
			return vaultProbeMsg{opGen: opGen}
		}
		exists, err := vault.RemoteHasVault(ctx, client)
		if parent.Err() != nil {
			return vaultProbeMsg{opGen: opGen}
		}
		if err != nil {
			return vaultProbeMsg{session: session, err: err, opGen: opGen}
		}
		return vaultProbeMsg{session: session, existing: exists, ok: true, opGen: opGen}
	}
}

func (m *App) linkVaultWebDAV(session vault.Session, pass string) tea.Cmd {
	opGen := m.vaultOpGen
	parent := m.vaultOpCtx
	if parent == nil {
		parent = context.Background()
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, 60*time.Second)
		defer cancel()
		if err := vault.ClientForSession(session).CheckWebDAV(ctx); err != nil {
			return vaultPullMsg{err: err, interactive: true, linked: true, opGen: opGen}
		}
		if parent.Err() != nil {
			return vaultPullMsg{opGen: opGen}
		}
		return withVaultOp(m.vaultCompleteLink(session, pass, false), opGen)
	}
}

func withVaultOp(msg tea.Msg, opGen uint64) tea.Msg {
	switch typed := msg.(type) {
	case vaultPullMsg:
		typed.opGen = opGen
		return typed
	case vaultConflictMsg:
		typed.opGen = opGen
		return typed
	default:
		return msg
	}
}
