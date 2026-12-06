package vault

// LoginPrompt is the passphrase step after a lookup of the remote vault.
// An existing vault asks for the passphrase that already encrypts it.
// An empty vault asks for a new passphrase and a confirmation.
type LoginPrompt struct {
	Existing  bool
	Directory bool // WebDAV directory, rather than a hosted account
}

// PassphraseRejected is shown when remote ciphertext does not open.
const PassphraseRejected = "That passphrase does not open this vault"

func (p LoginPrompt) subject() string {
	if p.Directory {
		return "directory"
	}
	return "account"
}

func (p LoginPrompt) Title() string {
	if p.Existing {
		return "Vault: existing passphrase"
	}
	return "Vault: new passphrase"
}

func (p LoginPrompt) Detail() string {
	if p.Existing {
		return "This " + p.subject() + " already has a vault. Enter that passphrase."
	}
	return "This " + p.subject() + " has no vault yet. Choose a passphrase."
}

func (p LoginPrompt) CLIPrompt() string {
	if p.Existing {
		if p.Directory {
			return "Existing vault in this directory. Enter the passphrase you already use"
		}
		return "Existing vault. Enter the passphrase you already use"
	}
	return "New vault. Choose a passphrase you will need on every computer"
}

func (p LoginPrompt) ConfirmCLI() string {
	return "Confirm the new passphrase"
}

func (p LoginPrompt) Placeholder() string {
	if p.Existing {
		return "existing passphrase"
	}
	return "new passphrase"
}

func (p LoginPrompt) ConfirmDetail() string {
	return "Re-enter the new passphrase"
}
