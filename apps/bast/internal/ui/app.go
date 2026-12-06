package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"bast/internal/cloud/sync"
	"bast/internal/doctor"
	"bast/internal/feature"
	"bast/internal/history"
	"bast/internal/keys"
	"bast/internal/metadata"
	"bast/internal/openssh"
	"bast/internal/paths"
	"bast/internal/sshconfig"
	"bast/internal/telemetry"
	"bast/internal/tunnel"
	"bast/internal/vault"
)

type section int

const (
	hostsSection section = iota
	keysSection
	vaultSection
	syncSection
	filesSection
	tunnelsSection
)

type field struct {
	label       string
	description string
	value       string
	placeholder string
	optional    bool
	hidden      bool
	secret      bool
	section     string
	options     []fieldOption
	selected    int
	customValue string
}

type fieldOption struct {
	label  string
	value  string
	custom bool
}

type form struct {
	title            string
	action           string
	fields           []field
	index            int
	revealed         int
	screen           string
	hubIndex         int
	pastedPrivateKey string
	pastedPublicKey  string
	selecting        bool
	validationError  string
	input            textinput.Model
	tunnelPick       int
	parent           *form
}

type loadedMsg struct {
	hosts            []sshconfig.Host
	keys             []keys.Key
	enrichmentErrors int
	err              error
}

type discoveredMsg struct {
	hosts []sshconfig.Host
	err   error
}

type syncDoneMsg struct {
	provider   string
	result     sync.Result
	err        error
	skipped    bool
	focusAlias string // when set, jump to Hosts with this alias selected
	notice     string
	opGen      uint64
}

type syncStatusMsg struct {
	status sync.Status
	err    error
}

type syncProgressMsg struct {
	provider string
	opGen    uint64
	label    string
}

type processDoneMsg struct {
	name       string
	err        error
	sshSession bool
}

type clearStatusMsg uint64

type reportResultMsg struct {
	err error
}

type updateAvailableMsg struct {
	version    string
	suggestion string
}

type historyLoadedMsg struct {
	suggestions []metadata.HistorySuggestion
	warnings    int
	err         error
}

type historyImportDoneMsg struct {
	id    string
	alias string
	err   error
}

type hostRowsCache struct {
	hostGeneration     uint64
	metadataRevision   uint64
	collapseGeneration uint64
	search             string
	showHidden         bool
	hostSignature      uint64
	rows               []hostRow
}

type hostListRowsCache struct {
	hostGeneration     uint64
	metadataRevision   uint64
	collapseGeneration uint64
	search             string
	showHidden         bool
	hostSignature      uint64
	historyCollapsed   bool
	suggestionSig      uint64
	entrySignature     uint64
	rows               []hostRow
}

type styleCache struct {
	ready  bool
	dark   bool
	styles styleSet
}

type App struct {
	boatMigrationConflict       *sshconfig.BoatMigrationConflict
	paths                       paths.Paths
	config                      sshconfig.Manager
	openSSH                     openssh.Client
	keyring                     keys.Manager
	metadata                    *metadata.Store
	syncer                      *sync.Engine
	hostMeta                    map[string]metadata.Host
	groupAppearance             map[string]metadata.GroupAppearance
	hostMetaRevision            uint64
	hostGeneration              uint64
	collapseRevision            uint64
	hostRowsCache               hostRowsCache
	hostListRowsCache           hostListRowsCache
	styleCache                  styleCache
	historySuggestions          []metadata.HistorySuggestion
	historyScanStarted          bool
	historyImporting            string
	historySuggestionsCollapsed bool

	section             section
	hosts               []sshconfig.Host
	keys                []keys.Key
	cursor              int
	search              string
	form                *form
	palette             bool
	paletteOffset       int
	credits             bool
	creditsChoice       int
	onboarding          bool
	onboardingTracked   bool
	onboardingReplay    bool
	onboardingPending   bool
	doctor              bool
	doctorOffset        int
	doctorLoading       bool
	doctorReport        doctor.Report
	showHidden          bool
	loading             bool
	enriching           bool
	autoSyncStarted     bool
	syncingProviders    map[string]bool
	syncOpGen           map[string]uint64
	status              string
	statusError         bool
	statusID            uint64
	errorOffset         int
	width               int
	height              int
	dark                bool
	nerdFont            bool
	windowsTerminal     bool
	noSync              bool
	noVault             bool
	version             string
	latestVersion       string
	updateSuggestion    string
	collapsedGroups     map[string]bool
	scrollbarDragging   bool
	syncStatus          sync.Status
	syncStatusAt        time.Time
	syncStatusProbing   bool
	syncProvider        string
	syncCursor          int
	syncListIndex       int
	vaultPassphrase     string
	vaultSession        *vault.Session
	vaultSessionChecked bool   // true after a session cache read or explicit set
	vaultAPIBase        string // remembered server URL (including unlinked preference)
	vaultStatus         string
	vaultLastSync       string
	vaultDirty          bool
	vaultBusy           string
	vaultBusyHoldLoad   bool
	vaultPushID         uint64
	vaultOpGen          uint64
	vaultOpCtx          context.Context
	vaultOpCancel       context.CancelFunc
	vaultRemoteRetry    bool // one-shot auto-recovery after ErrRemoteUpdated
	vaultConflict       *vaultConflictState
	syncBusy            string          // full-screen Sync overlay for long ops (e.g. boat create)
	syncActivity        string          // footer label while a provider op runs (e.g. "resuming…")
	syncProgressCh      chan string     // live labels for long Sync ops (Vercel cleanup)
	sandboxConnectAfter string          // after sandbox resume+reload, SSH into this alias
	syncInvCollapsed    map[string]bool // session-only status-group collapse on provider pages

	files filesState

	selectAfterLoadSection section
	selectAfterLoadName    string
	selectAfterLoadEntry   string
	tunnelSup              *tunnel.Supervisor
	tunnelMgr              *tunnel.Manager
	tunnelMgrErr           error
	importNotice           string
	importErr              error
	tunnelTicking          bool
	selectAfterLoadGroup   bool
}

func New(p paths.Paths, client openssh.Client, version string) (*App, error) {
	store, err := metadata.Open(p.StateFile)
	if err != nil {
		return nil, err
	}
	app := &App{
		paths: p,
		config: sshconfig.Manager{
			Home: p.Home, MainConfig: p.MainConfig, ManagedDir: p.ManagedDir,
			ManagedConfig: p.ManagedConfig, ManagedKeys: p.ManagedKeys,
			SyncGCPConfig: p.SyncGCPConfig, SyncAWSConfig: p.SyncAWSConfig, SyncAzureConfig: p.SyncAzureConfig, SyncBoatConfig: p.SyncBoatConfig, SyncUpstashConfig: p.SyncUpstashConfig, SyncVercelConfig: p.SyncVercelConfig, SyncHetznerConfig: p.SyncHetznerConfig, SyncBitqateConfig: p.SyncBitqateConfig, SyncRailwayConfig: p.SyncRailwayConfig, SyncFlyConfig: p.SyncFlyConfig, SyncDigitalOceanConfig: p.SyncDigitalOceanConfig, SyncBoxdConfig: p.SyncBoxdConfig,
		},
		openSSH:          client,
		keyring:          keys.Manager{Paths: p, SSHKeygen: client.SSHKeygen, SSHAdd: client.SSHAdd},
		metadata:         store,
		syncer:           sync.New(p, store),
		loading:          true,
		dark:             true,
		nerdFont:         detectNerdFont(os.Getenv),
		windowsTerminal:  windowsTerminalSession(os.Getenv),
		noSync:           feature.SyncDisabled(),
		noVault:          feature.VaultDisabled(),
		version:          version,
		collapsedGroups:  collapsedGroupsFromPrefs(store.Preferences().CollapsedGroups),
		syncingProviders: map[string]bool{},
		syncOpGen:        map[string]uint64{},
	}
	if err := app.config.MigrateBoatSync(); err != nil && !errors.As(err, &app.boatMigrationConflict) {
		return nil, err
	}
	app.hostMeta, app.hostMetaRevision = store.HostsSnapshot()
	app.groupAppearance = store.Groups()
	app.historySuggestions = store.HistoryImport().Pending
	app.onboardingPending = store.ShouldOnboard()
	if pass, err := vault.LoadPassphrase(vault.PassphrasePath(p.StateFile)); err == nil && pass != "" {
		app.vaultPassphrase = pass
	}
	app.refreshVaultSessionCache()
	sup, err := tunnel.Open(filepath.Join(tunnel.CacheDir(p.Home), "tunnels"), client.SSH)
	if err != nil {
		return nil, err
	}
	app.tunnelSup = sup
	exe, exeErr := os.Executable()
	if exeErr != nil {
		app.tunnelMgrErr = exeErr
	} else if mgr, err := tunnel.NewManager(tunnel.CacheDir(p.Home), exe); err != nil {
		app.tunnelMgrErr = err
	} else {
		app.tunnelMgr = mgr
	}
	if result, err := tunnel.ImportConfigForwards(app.config, store); err != nil {
		app.importErr = err
	} else {
		for _, alias := range result.Migrated {
			if sup.ConfigOpen(alias) {
				sup.CloseConfig(alias)
				result.Closed = append(result.Closed, alias)
			}
		}
		app.importNotice = result.Notice()
	}
	return app, nil
}

func (m *App) takeStartupNotice(enrichmentErrors int) tea.Cmd {
	var parts []string
	if m.importNotice != "" {
		parts = append(parts, m.importNotice)
		m.importNotice = ""
	}
	if enrichmentErrors > 0 {
		parts = append(parts, fmt.Sprintf("%d host details could not be resolved", enrichmentErrors))
	}
	if len(parts) == 0 {
		return nil
	}
	return m.setNotice(strings.Join(parts, ". "))
}

func (m *App) providerSyncing(provider string) bool {
	return m.syncingProviders[provider]
}

func (m *App) anySyncing() bool {
	return len(m.syncingProviders) > 0
}

func (m *App) beginProviderOp(provider string) uint64 {
	if m.syncingProviders == nil {
		m.syncingProviders = map[string]bool{}
	}
	if m.syncOpGen == nil {
		m.syncOpGen = map[string]uint64{}
	}
	m.syncOpGen[provider]++
	m.syncingProviders[provider] = true
	m.clearProviderProbeError(provider)
	return m.syncOpGen[provider]
}

func (m *App) clearProviderProbeError(provider string) {
	switch provider {
	case "gcp":
		m.syncStatus.GCP.GCloudError = ""
	case "aws":
		m.syncStatus.AWS.AWSCLIError = ""
	case "azure":
		m.syncStatus.Azure.AzureCLIError = ""
		m.syncStatus.Azure.SSHExtensionError = ""
		m.syncStatus.Azure.BastionExtensionError = ""
	case "boat":
		m.syncStatus.Boat.BoatCLIError = ""
	case "upstash":
		m.syncStatus.Upstash.Error = ""
	case "vercel":
		m.syncStatus.Vercel.Error = ""
	case "hetzner":
		m.syncStatus.Hetzner.Error = ""
	case "bitqate":
		m.syncStatus.Bitqate.Error = ""
	case "railway":
		m.syncStatus.Railway.Error = ""
	case "fly":
		m.syncStatus.Fly.FlyCLIError = ""
	case "digitalocean":
		m.syncStatus.DigitalOcean.DOCTLError = ""
	case "boxd":
		m.syncStatus.Boxd.BoxdCLIError = ""
	}
}

func (m *App) providerOpGen(provider string) uint64 {
	if m.syncOpGen == nil {
		return 0
	}
	return m.syncOpGen[provider]
}

func (m *App) staleOpGen(provider string, opGen uint64) bool {
	return opGen != 0 && m.providerOpGen(provider) != opGen
}

func (m *App) staleProviderOp(msg syncDoneMsg) bool {
	return m.staleOpGen(msg.provider, msg.opGen)
}

func (m *App) syncCompletionNotice(provider string, count int) string {
	type providerCount struct {
		id      string
		name    string
		enabled bool
		count   int
	}
	gcp := m.metadata.GCP()
	aws := m.metadata.AWS()
	azure := m.metadata.Azure()
	boat := m.metadata.Boat()
	upstash := m.metadata.Upstash()
	vercel := m.metadata.Vercel()
	providers := []providerCount{
		{id: "gcp", name: "GCP", enabled: gcp.Enabled, count: gcp.LastInstanceCount},
		{id: "aws", name: "AWS", enabled: aws.Enabled, count: aws.LastInstanceCount},
		{id: "azure", name: "Azure", enabled: azure.Enabled, count: azure.LastInstanceCount},
		{id: "boat", name: "Boat", enabled: boat.Enabled, count: boat.LastInstanceCount},
		{id: "upstash", name: "Upstash", enabled: upstash.Enabled, count: upstash.LastInstanceCount},
		{id: "vercel", name: "Vercel", enabled: vercel.Enabled, count: vercel.LastInstanceCount},
		{id: "hetzner", name: "Hetzner", enabled: m.metadata.Hetzner().Enabled, count: m.metadata.Hetzner().LastInstanceCount},
		{id: "bitqate", name: "BitQate", enabled: m.metadata.Bitqate().Enabled, count: m.metadata.Bitqate().LastInstanceCount},
		{id: "railway", name: "Railway", enabled: m.metadata.Railway().Enabled, count: m.metadata.Railway().LastInstanceCount},
		{id: "fly", name: "Fly", enabled: m.metadata.Fly().Enabled, count: m.metadata.Fly().LastInstanceCount},
		{id: "digitalocean", name: "DigitalOcean", enabled: m.metadata.DigitalOcean().Enabled, count: m.metadata.DigitalOcean().LastInstanceCount},
		{id: "boxd", name: "boxd", enabled: m.metadata.Boxd().Enabled, count: m.metadata.Boxd().LastInstanceCount},
	}
	parts := make([]string, 0, len(providers))
	for _, item := range providers {
		if !item.enabled {
			continue
		}
		if item.id == provider {
			item.count = count
		}
		parts = append(parts, fmt.Sprintf("%s %d", item.name, item.count))
	}
	if len(parts) > 1 {
		return strings.Join(parts, " · ")
	}
	return fmt.Sprintf("Synced %d %s instances", count, strings.ToUpper(provider))
}

func (m *App) Init() tea.Cmd {
	if m.syncingProviders == nil {
		m.syncingProviders = map[string]bool{}
	}
	// First frame: discover hosts only. Theme probe, update check, and AutoSync
	// start after hosts are painted so startup never waits on the network or CLIs.
	return m.loadCmd()
}

func (m *App) autoSyncCmds() tea.Cmd {
	if m.autoSyncStarted {
		return nil
	}
	m.autoSyncStarted = true
	if m.syncingProviders == nil {
		m.syncingProviders = map[string]bool{}
	}
	if m.noSync {
		if m.noVault {
			return nil
		}
		return m.vaultPullCmd(false)
	}
	var autoSyncCmds []tea.Cmd
	if m.metadata.GCP().Enabled && m.metadata.GCP().AutoSync && !m.syncingProviders["gcp"] {
		m.beginProviderOp("gcp")
		autoSyncCmds = append(autoSyncCmds, m.syncGCPCmd())
	}
	if m.metadata.AWS().Enabled && m.metadata.AWS().AutoSync && !m.syncingProviders["aws"] {
		m.beginProviderOp("aws")
		autoSyncCmds = append(autoSyncCmds, m.syncAWSCmd())
	}
	if m.metadata.Azure().Enabled && m.metadata.Azure().AutoSync && !m.syncingProviders["azure"] {
		m.beginProviderOp("azure")
		autoSyncCmds = append(autoSyncCmds, m.syncAzureCmd())
	}
	if boat := m.metadata.Boat(); !boat.Disabled && m.boatMigrationConflict == nil && !m.syncingProviders["boat"] {
		if boat.Enabled && boat.AutoSync {
			m.beginProviderOp("boat")
			autoSyncCmds = append(autoSyncCmds, m.syncBoatCmd())
		} else if !boat.Enabled {
			m.beginProviderOp("boat")
			autoSyncCmds = append(autoSyncCmds, m.autoConnectBoatCmd())
		}
	}
	if upstash := m.metadata.Upstash(); !upstash.Disabled && !m.syncingProviders["upstash"] {
		if upstash.Enabled && upstash.AutoSync {
			m.beginProviderOp("upstash")
			autoSyncCmds = append(autoSyncCmds, m.syncUpstashCmd())
		} else if !upstash.Enabled && m.upstashHasKey() {
			m.beginProviderOp("upstash")
			autoSyncCmds = append(autoSyncCmds, m.autoConnectUpstashCmd())
		}
	}
	if vercel := m.metadata.Vercel(); !vercel.Disabled && !m.syncingProviders["vercel"] {
		if vercel.Enabled && vercel.AutoSync {
			m.beginProviderOp("vercel")
			autoSyncCmds = append(autoSyncCmds, m.syncVercelCmd())
		} else if !vercel.Enabled && m.vercelReady() {
			m.beginProviderOp("vercel")
			autoSyncCmds = append(autoSyncCmds, m.autoConnectVercelCmd())
		}
	}
	if hetzner := m.metadata.Hetzner(); hetzner.Enabled && hetzner.AutoSync && !m.syncingProviders["hetzner"] {
		m.beginProviderOp("hetzner")
		autoSyncCmds = append(autoSyncCmds, m.syncHetznerCmd())
	}
	if bitqate := m.metadata.Bitqate(); bitqate.Enabled && bitqate.AutoSync && !m.syncingProviders["bitqate"] {
		m.beginProviderOp("bitqate")
		autoSyncCmds = append(autoSyncCmds, m.syncBitqateCmd())
	}
	if railway := m.metadata.Railway(); !railway.Disabled && !m.syncingProviders["railway"] {
		if railway.Enabled && railway.AutoSync {
			m.beginProviderOp("railway")
			autoSyncCmds = append(autoSyncCmds, m.syncRailwayCmd())
		} else if !railway.Enabled && m.railwayHasToken() {
			m.beginProviderOp("railway")
			autoSyncCmds = append(autoSyncCmds, m.autoConnectRailwayCmd())
		}
	}
	if fly := m.metadata.Fly(); !fly.Disabled && fly.Enabled && fly.AutoSync && !m.syncingProviders["fly"] {
		m.beginProviderOp("fly")
		autoSyncCmds = append(autoSyncCmds, m.syncFlyCmd())
	}
	if ocean := m.metadata.DigitalOcean(); ocean.Enabled && ocean.AutoSync && !m.syncingProviders["digitalocean"] {
		m.beginProviderOp("digitalocean")
		autoSyncCmds = append(autoSyncCmds, m.syncDigitalOceanCmd())
	}
	if boxd := m.metadata.Boxd(); !boxd.Disabled && boxd.Enabled && boxd.AutoSync && !m.syncingProviders["boxd"] {
		m.beginProviderOp("boxd")
		autoSyncCmds = append(autoSyncCmds, m.syncBoxdCmd())
	}
	if pull := m.vaultPullCmd(false); pull != nil {
		autoSyncCmds = append(autoSyncCmds, pull)
	}
	if len(autoSyncCmds) == 0 {
		return nil
	}
	return tea.Sequence(autoSyncCmds...)
}

func (m *App) postPaintCmds() tea.Cmd {
	if updateCmd := m.checkForUpdateCmd(); updateCmd != nil {
		return updateCmd
	}
	return nil
}

func (m *App) historyScanCmd(hosts []sshconfig.Host) tea.Cmd {
	if m.historyScanStarted {
		return nil
	}
	m.historyScanStarted = true
	hostSnapshot := append([]sshconfig.Host(nil), hosts...)
	return func() tea.Msg {
		var warningCount int
		for range 3 {
			previous, revision := m.metadata.HistoryImportSnapshot()
			next, warnings := history.Scan(m.paths.Home, os.Getenv, previous, hostSnapshot)
			warningCount = len(warnings)
			committed, ok, err := m.metadata.CommitHistoryImport(revision, next)
			if err != nil {
				return historyLoadedMsg{suggestions: previous.Pending, warnings: warningCount, err: err}
			}
			if ok {
				return historyLoadedMsg{suggestions: committed.Pending, warnings: warningCount}
			}
		}
		return historyLoadedMsg{suggestions: m.metadata.HistoryImport().Pending, warnings: warningCount}
	}
}

func (m *App) Update(message tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := message.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if m.palette {
			m.clampPaletteOffset()
		}
		if m.doctor {
			m.clampDoctorOffset()
		}
		return m, nil
	case tea.BackgroundColorMsg:
		m.dark = msg.IsDark()
		return m, nil
	case loadedMsg:
		m.loading = false
		m.enriching = false
		if m.vaultBusyHoldLoad {
			m.vaultBusyHoldLoad = false
			m.clearVaultBusy()
		}
		if msg.hosts != nil {
			m.hosts = msg.hosts
			m.sortHosts()
		}
		if msg.err != nil {
			m.sandboxConnectAfter = ""
			m.setError(msg.err)
			return m, m.autoSyncCmds()
		}
		if m.importErr != nil {
			err := m.importErr
			m.importErr = nil
			m.importNotice = ""
			m.setError(err)
			return m, m.autoSyncCmds()
		}
		m.keys = msg.keys
		m.selectAfterLoad()
		notice := m.takeStartupNotice(msg.enrichmentErrors)
		if cmd := m.connectAfterSandboxResume(); cmd != nil {
			cmds := []tea.Cmd{cmd}
			if notice != nil {
				cmds = append(cmds, notice)
			}
			return m, tea.Batch(cmds...)
		}
		if notice != nil {
			return m, tea.Batch(m.autoSyncCmds(), notice)
		}
		return m, m.autoSyncCmds()
	case doctorDoneMsg:
		if !m.doctor {
			return m, nil
		}
		m.doctorLoading = false
		m.doctorReport = msg.report
		m.clampDoctorOffset()
		return m, nil
	case discoveredMsg:
		if msg.err != nil {
			m.loading = false
			m.enriching = false
			m.onboardingPending = false
			m.setError(msg.err)
			cmds := []tea.Cmd{tea.RequestBackgroundColor}
			if cmd := m.postPaintCmds(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			if cmd := m.historyScanCmd(m.hosts); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return m, tea.Batch(cmds...)
		}
		previous := make(map[string]sshconfig.Host, len(m.hosts))
		for _, host := range m.hosts {
			previous[host.Alias] = host
		}
		for i := range msg.hosts {
			if host, ok := previous[msg.hosts[i].Alias]; ok {
				if msg.hosts[i].Resolved.HostName == "" {
					msg.hosts[i].Resolved = host.Resolved
				}
				if host.KnownHost {
					msg.hosts[i].KnownHost = true
				}
			}
		}
		m.hosts = msg.hosts
		m.sortHosts()
		// Hosts are usable from config parse; clear loading now and enrich quietly.
		m.loading = false
		m.enriching = true
		m.decideOnboarding()
		cmds := []tea.Cmd{m.enrichCmd(m.hosts), tea.RequestBackgroundColor}
		if cmd := m.postPaintCmds(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if cmd := m.historyScanCmd(m.hosts); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)
	case historyLoadedMsg:
		if msg.err == nil {
			m.historySuggestions = msg.suggestions
			m.clampCursor()
		}
		if msg.err != nil {
			return m, m.setNotice("Couldn't save shell history scan")
		}
		if msg.warnings > 0 {
			return m, m.setNotice("Some shell history couldn't be read")
		}
		return m, nil
	case historyImportDoneMsg:
		if m.historyImporting == msg.id {
			m.historyImporting = ""
		}
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		m.removeHistorySuggestion(msg.id)
		m.selectAfterLoadSection, m.selectAfterLoadName, m.selectAfterLoadGroup = hostsSection, msg.alias, false
		m.loading = true
		m.enriching = false
		return m, tea.Batch(m.loadCmd(), m.setNotice("Host added"))
	case reportResultMsg:
		if msg.err != nil {
			return m, m.setNotice("Couldn't send report")
		}
		return m, m.setNotice("Report sent")
	case syncProgressMsg:
		return m, m.handleSyncProgress(msg)
	case syncDoneMsg:
		if m.staleProviderOp(msg) {
			return m, nil
		}
		delete(m.syncingProviders, msg.provider)
		m.syncProgressCh = nil
		m.clearSyncBusy()
		m.syncActivity = ""
		m.clampSyncCursor(m.syncMenuItems())
		if msg.skipped {
			m.sandboxConnectAfter = ""
			return m, m.syncStatusCmd()
		}
		if msg.err != nil {
			m.sandboxConnectAfter = ""
			telemetry.Track("sync_"+msg.provider+"_fail", m.version)
			m.setError(msg.err)
			return m, m.syncStatusCmd()
		}
		m.clearProviderProbeError(msg.provider)
		label := strings.ToUpper(msg.provider)
		notice := m.syncCompletionNotice(msg.provider, msg.result.Count)
		if msg.provider == "vercel" {
			if n := len(m.metadata.Vercel().Unrestorable); n > 0 && msg.notice == "" {
				notice += fmt.Sprintf(" · %d unrestorable", n)
			}
		}
		connectAfter := m.sandboxConnectAfter
		if msg.result.Error == "disabled" {
			m.sandboxConnectAfter = ""
			notice = label + " sync disconnected"
			telemetry.Track("sync_"+msg.provider+"_disable", m.version)
		} else if msg.notice != "" {
			notice = msg.notice
			telemetry.Track("sync_"+msg.provider, m.version)
		} else if msg.focusAlias != "" {
			notice = "Created " + msg.focusAlias
			m.selectAfterLoadSection = hostsSection
			m.selectAfterLoadName = msg.focusAlias
			m.selectAfterLoadGroup = false
			m.section = hostsSection
			m.syncProvider = ""
			telemetry.Track("sync_"+msg.provider, m.version)
		} else if connectAfter != "" {
			m.selectAfterLoadSection = hostsSection
			m.selectAfterLoadName = connectAfter
			m.selectAfterLoadGroup = false
			m.section = hostsSection
			telemetry.Track("sync_"+msg.provider, m.version)
			m.loading = true
			m.enriching = false
			return m, tea.Batch(m.loadCmd(), m.syncStatusCmd())
		} else if strings.HasPrefix(msg.result.Error, "created ") {
			// Legacy create notice path; prefer focusAlias for navigation.
			notice = strings.TrimPrefix(msg.result.Error, "created ")
			if notice != "" {
				notice = "Created " + notice
			} else {
				notice = "Sandbox created"
			}
			telemetry.Track("sync_"+msg.provider, m.version)
		} else {
			if msg.result.Error != "" {
				notice += " (with warnings)"
			}
			telemetry.Track("sync_"+msg.provider, m.version)
		}
		m.loading = true
		m.enriching = false
		return m, tea.Batch(m.loadCmd(), m.syncStatusCmd(), m.setNotice(notice))
	case syncStatusMsg:
		m.syncStatusProbing = false
		if msg.err == nil {
			m.syncStatus = msg.status
			m.syncStatusAt = time.Now()
		}
		return m, nil
	case providerLoginDoneMsg:
		return m, m.syncStatusCmd()
	case vaultOTPStartedMsg:
		m.clearVaultBusy()
		if msg.err != nil {
			telemetry.Track("vault_link_fail", m.version)
			m.setError(msg.err)
			return m, nil
		}
		m.openVaultCodeForm(msg.email, msg.apiBase)
		return m, m.setNotice("Code sent to " + msg.email)
	case vaultOTPVerifiedMsg:
		m.clearVaultBusy()
		if msg.err != nil {
			telemetry.Track("vault_link_fail", m.version)
			m.setError(msg.err)
			return m, nil
		}
		m.beginVaultBusy("Checking vault…")
		return m, m.probeVaultCmd(vault.Session{
			Email:    msg.email,
			Token:    msg.token,
			UserID:   msg.userID,
			DeviceID: msg.deviceID,
			APIBase:  msg.apiBase,
		})
	case vaultProbeMsg:
		if msg.opGen != 0 && msg.opGen != m.vaultOpGen {
			return m, nil
		}
		m.clearVaultBusy()
		if !msg.ok && msg.err == nil {
			return m, nil
		}
		if msg.err != nil {
			telemetry.Track("vault_link_fail", m.version)
			if msg.session.Backend == "webdav" {
				m.reopenVaultWebDAVForm(msg.session, msg.err.Error())
				return m, nil
			}
			m.setError(msg.err)
			return m, nil
		}
		m.openVaultPassphraseForm(msg.session, msg.existing)
		return m, nil
	case vaultUnlockedMsg:
		m.clearVaultBusy()
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		m.rememberVaultPassphrase(msg.passphrase)
		telemetry.Track("vault_unlock", m.version)
		if msg.next == "vault_sync" {
			return m.runVaultAction(msg.next)
		}
		return m, m.setNotice("Vault unlocked")
	case vaultPullMsg:
		if msg.opGen != 0 && msg.opGen != m.vaultOpGen {
			return m, nil
		}
		if msg.err != nil && msg.retrySession != nil {
			m.vaultBusyHoldLoad = false
			m.clearVaultBusy()
			if msg.badPassphrase {
				m.forgetVaultPassphrase()
			}
			m.vaultStatus = ""
			if msg.linked {
				telemetry.Track("vault_link_fail", m.version)
			}
			m.openVaultPassphraseForm(*msg.retrySession, msg.retryExisting)
			if m.form != nil {
				m.form.validationError = msg.err.Error()
			}
			return m, nil
		}
		if msg.session != nil {
			m.setVaultSession(msg.session)
		}
		if msg.passphrase != "" {
			m.rememberVaultPassphrase(msg.passphrase)
		}
		if msg.err != nil {
			m.vaultBusyHoldLoad = false
			m.clearVaultBusy()
			if msg.badPassphrase {
				m.forgetVaultPassphrase()
			}
			m.vaultStatus = msg.err.Error()
			if msg.linked {
				telemetry.Track("vault_link_fail", m.version)
			} else if msg.thenPush {
				telemetry.Track("vault_sync_fail", m.version)
			}
			if !msg.interactive {
				return m, nil
			}
			m.setError(msg.err)
			return m, nil
		}
		if msg.revision != "" {
			m.vaultLastSync = time.Now().Local().Format("15:04:05")
			if m.vaultSession != nil {
				m.vaultSession.Revision = msg.revision
			}
		}
		m.vaultStatus = ""
		if msg.linked {
			telemetry.Track("vault_link", m.version)
		}
		if msg.thenPush {
			m.vaultBusyHoldLoad = false
			m.keepVaultBusy("Syncing vault…")
			m.vaultStatus = "syncing…"
			var cmds []tea.Cmd
			if msg.changed {
				cmds = append(cmds, m.loadCmd())
			}
			cmds = append(cmds, m.vaultPushCmdOpts(true))
			return m, tea.Batch(cmds...)
		}
		if msg.changed {
			// Keep the Sync/Vault body blocked through host reload so linking
			// does not flash the vault menu between network work and apply.
			if m.vaultBusy == "" {
				m.vaultBusy = "Updating…"
			}
			m.vaultBusyHoldLoad = true
			m.loading = true
			notice := msg.notice
			if notice == "" {
				notice = "Vault pulled"
			}
			return m, tea.Batch(m.loadCmd(), m.setNotice(notice))
		}
		m.vaultBusyHoldLoad = false
		m.clearVaultBusy()
		if msg.notice != "" {
			return m, m.setNotice(msg.notice)
		}
		return m, nil
	case vaultConflictMsg:
		if msg.opGen != 0 && msg.opGen != m.vaultOpGen {
			return m, nil
		}
		m.clearVaultBusy()
		if msg.session != nil {
			m.setVaultSession(msg.session)
		}
		if msg.forLink && msg.passphrase != "" {
			m.rememberVaultPassphrase(msg.passphrase)
		}
		m.vaultStatus = fmt.Sprintf("%d sync conflicts · choose keep local or keep remote", msg.count)
		m.openVaultConflictForm(msg)
		return m, nil
	case vaultPushMsg:
		if msg.opGen != 0 && msg.opGen != m.vaultOpGen {
			return m, nil
		}
		m.clearVaultBusy()
		if msg.session != nil {
			m.setVaultSession(msg.session)
		}
		if msg.err != nil {
			if msg.badPassphrase {
				m.forgetVaultPassphrase()
			}
			if errors.Is(msg.err, vault.ErrRemoteUpdated) {
				m.vaultStatus = "Remote vault changed"
				if m.vaultRemoteRetry {
					// Already attempted pull+push once; stop so Sync cannot hang forever.
					m.vaultRemoteRetry = false
					if msg.synced {
						telemetry.Track("vault_sync_fail", m.version)
					}
					return m, m.setNotice("Remote vault changed · Sync now again")
				}
				m.beginVaultBusy("Syncing vault…")
				m.vaultRemoteRetry = true
				return m, tea.Batch(
					m.setNotice("Remote vault changed · syncing"),
					m.vaultPullCmdOpts(true, true),
				)
			}
			m.vaultRemoteRetry = false
			m.vaultStatus = msg.err.Error()
			if msg.synced {
				telemetry.Track("vault_sync_fail", m.version)
				return m, m.setNotice("Vault sync failed")
			}
			return m, m.setNotice("Vault push failed")
		}
		m.vaultRemoteRetry = false
		if msg.passphrase != "" && (msg.resetPassphrase || msg.rotatePassphrase) {
			m.rememberVaultPassphrase(msg.passphrase)
		}
		m.vaultDirty = false
		m.vaultLastSync = time.Now().Local().Format("15:04:05")
		m.vaultStatus = ""
		notice := "Vault pushed"
		if msg.resetPassphrase {
			notice = "Vault passphrase reset · remote replaced"
			telemetry.Track("vault_passphrase_reset", m.version)
		} else if msg.rotatePassphrase {
			notice = "Vault passphrase rotated"
			telemetry.Track("vault_passphrase_rotate", m.version)
		} else if msg.synced {
			notice = "Vault synced"
			telemetry.Track("vault_sync", m.version)
		}
		if msg.applied {
			m.loading = true
			return m, tea.Batch(m.loadCmd(), m.setNotice(notice))
		}
		return m, m.setNotice(notice)
	case tunnelResultMsg:
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		return m, m.setNotice(msg.notice)
	case tunnelTickMsg:
		return m, m.tunnelTick()
	case vaultPushDebounceMsg:
		if msg.id != m.vaultPushID || !m.vaultDirty {
			return m, nil
		}
		return m, m.vaultPushCmd()
	case entryStatusMsg:
		m.status, m.statusError = msg.text, false
		return m, msg.next
	case entryOpenedMsg:
		if msg.err != nil {
			m.setError(msg.err)
			return m, nil
		}
		if msg.id != "" {
			if err := m.metadata.RecordEntryUse(msg.id); err != nil {
				m.setError(err)
				return m, nil
			}
		}
		return m, m.setNotice(msg.notice)
	case processDoneMsg:
		m.loading = true
		m.enriching = false
		if msg.sshSession {
			m.statusID++
			m.status, m.statusError = "", false
			m.errorOffset = 0
			return m, m.loadCmd()
		}
		if msg.err != nil {
			m.showError(msg.name + ": " + openssh.FormatError(msg.err))
			return m, m.loadCmd()
		}
		return m, tea.Batch(m.loadCmd(), m.setNotice(msg.name+" completed"))
	case filesListMsg:
		return m, m.handleFilesListMsg(msg)
	case filesConnectMsg:
		return m, m.handleFilesConnectMsg(msg)
	case filesTransferDoneMsg:
		return m, m.handleFilesTransferDone(msg)
	case filesTransferProgressMsg:
		return m, m.handleFilesTransferProgress(msg)
	case filesOpDoneMsg:
		return m, m.handleFilesOpDone(msg)
	case filesPreviewMsg:
		return m, m.handleFilesPreviewMsg(msg)
	case clearStatusMsg:
		if uint64(msg) == m.statusID && !m.statusError {
			m.status = ""
		}
		return m, nil
	case updateAvailableMsg:
		m.latestVersion, m.updateSuggestion = msg.version, msg.suggestion
		return m, nil
	case tea.MouseClickMsg:
		return m.updateMouse(msg)
	case tea.MouseMotionMsg:
		return m.updateMouseMotion(msg)
	case tea.MouseReleaseMsg:
		m.scrollbarDragging = false
		return m, nil
	case tea.MouseWheelMsg:
		return m.updateMouseWheel(msg)
	case tea.PasteMsg:
		if m.form != nil {
			return m.updateFormPaste(msg)
		}
		if m.section == filesSection {
			m.initFilesState()
			pane := m.filesFocusedPane()
			if pane.pathEdit {
				return m.updateFilesPathInputMsg(pane, msg)
			}
		}
		return m, nil
	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			m.closeOwnedTunnels()
			return m, tea.Quit
		}
		if m.onboarding {
			return m.updateOnboarding(msg.String())
		}
		if m.palette {
			return m.updatePalette(msg)
		}
		if msg.String() == "?" || (msg.String() == "/" && m.slashOpensSheet()) {
			m.openPalette()
			return m, nil
		}
		return m.routeKey(msg)
	}
	return m, nil
}

func (m *App) updatePalette(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "/", "?", "esc":
		m.closePalette()
		return m, nil
	case "pgup":
		if m.paletteOverflow() {
			m.scrollPalette(-m.paletteVisibleRows())
			return m, nil
		}
	case "pgdown":
		if m.paletteOverflow() {
			m.scrollPalette(m.paletteVisibleRows())
			return m, nil
		}
	}
	if !m.paletteHasKey(key) {
		return m, nil
	}
	m.closePalette()
	return m.routeKey(msg)
}

func (m *App) routeKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.statusError && m.status != "" {
		switch msg.String() {
		case "q":
			m.closeOwnedTunnels()
			return m, tea.Quit
		case "space":
			if telemetry.Enabled() {
				report := telemetry.Report{
					Message: m.status,
					Version: m.version,
					Context: "tui",
				}
				m.statusID++
				m.status, m.statusError = "Sending report…", false
				m.errorOffset = 0
				return m, func() tea.Msg {
					return reportResultMsg{err: telemetry.ReportError(report)}
				}
			}
			m.dismissError()
			return m, nil
		case "enter", "esc", "backspace", "ctrl+h":
			m.dismissError()
		case "up", "k":
			m.scrollError(-1)
		case "down", "j":
			m.scrollError(1)
		case "pgup":
			m.scrollError(-m.errorPage())
		case "pgdown":
			m.scrollError(m.errorPage())
		case "g", "home":
			m.errorOffset = 0
		case "G", "end":
			m.errorOffset = m.maxErrorOffset()
		}
		return m, nil
	}
	if msg.String() == "esc" && m.vaultBusy != "" && m.form == nil {
		m.cancelVaultOp()
		return m, m.setNotice("Vault cancelled")
	}
	if m.form != nil {
		return m.updateForm(msg)
	}
	if m.onboarding {
		return m.updateOnboarding(msg.String())
	}
	return m.updateKeys(msg)
}

func (m *App) View() tea.View {
	content := m.render()
	view := tea.NewView(content)
	view.AltScreen = true
	view.MouseMode = tea.MouseModeCellMotion
	if m.form != nil && !isHostForm(m.form) {
		view.MouseMode = tea.MouseModeNone
	}
	view.WindowTitle = "Bast: SSH picker"
	return view
}

var _ tea.Model = (*App)(nil)
