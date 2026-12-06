package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"bast/internal/files"
	"bast/internal/sshconfig"
)

type filesPaneKind int

const (
	filesPaneLocal filesPaneKind = iota
	filesPaneRemote
)

type filesPane struct {
	kind        filesPaneKind
	cwd         string
	entries     []files.Entry
	cursor      int
	offset      int
	marked      map[string]struct{}
	rangeAnchor *int
	showHidden  bool
	pathEdit    bool
	pathInput   textinput.Model
	err         string
	loading     bool
	listGen     uint64
	connectGen  uint64

	session       *files.Session
	alias         string
	connecting    bool
	connectCancel context.CancelFunc
	// disconnected keeps alias and cwd after the SFTP transport dies.
	disconnected bool
	// reconnectPath is the directory a reconnect should reopen. It survives a
	// failed attempt so the next r returns to the same place.
	reconnectPath string
	hostCursor    int
	hostSearch    string
}

type filesTransferJob struct {
	move    bool
	sources []string
	dest    string
	src     files.Endpoint
	dst     files.Endpoint
	srcPane int
	dstPane int
}

type transferSample struct {
	at    time.Time
	bytes int64
}

type filesTransfer struct {
	cancel     context.CancelFunc
	active     bool
	move       bool
	gen        uint64
	preparing  bool
	name       string
	done       int
	total      int
	bytes      int64
	bytesFound int64
	fileSize   int64
	fileDone   int64
	failures   int
	walkDone   bool
	progressCh chan files.Progress
	queue      []filesTransferJob
	dropQueue  bool
	srcPane    int
	dstPane    int
	srcSession *files.Session
	dstSession *files.Session
	samples    []transferSample
	lastSample time.Time
}

type filesTransferProgressMsg struct {
	gen      uint64
	progress files.Progress
}

type filesJump struct {
	active bool
	query  string
	labels map[string]int // label -> index in pane.entries
}

type filesState struct {
	panes       [2]filesPane
	focus       int
	transfer    filesTransfer
	jump        filesJump
	chmod       filesChmod
	info        bool
	preview     filesPreview
	deletePaths []string
	ready       bool
}

type filesListMsg struct {
	pane    int
	cwd     string
	gen     uint64
	entries []files.Entry
	err     error
}

type filesConnectMsg struct {
	pane     int
	gen      uint64
	session  *files.Session
	cwd      string
	err      error
	alias    string
	fellBack bool
}

type filesTransferDoneMsg struct {
	err     error
	move    bool
	gen     uint64
	dstPane int
}

type filesOpDoneMsg struct {
	pane   int
	action string
	err    error
	notice string
}

func (m *App) initFilesState() {
	if m.files.ready {
		return
	}
	for i := range m.files.panes {
		m.files.panes[i] = filesPane{
			kind:      filesPaneRemote,
			marked:    map[string]struct{}{},
			pathInput: newFilesPathInput(m.terminalWidth()),
		}
	}
	m.files.focus = 0
	m.files.ready = true
}

func newFilesPathInput(width int) textinput.Model {
	input := textinput.New()
	input.Prompt = ""
	input.SetWidth(max(20, width-8))
	return input
}

func (m *App) enterFilesSection() tea.Cmd {
	m.initFilesState()
	m.section = filesSection
	m.search = ""
	// Both panes stay on the host picker until Local or a host is chosen.
	// Returning to Files keeps whatever each pane already opened.
	return nil
}

func (m *App) openFilesForHost(host sshconfig.Host) tea.Cmd {
	if host.Synced && host.SyncSource == "vercel" {
		return m.setNotice("Vercel Sandboxes are not OpenSSH; SFTP is unavailable")
	}
	m.initFilesState()
	m.section = filesSection
	m.search = ""
	m.files.focus = 1
	cmds := []tea.Cmd{m.connectFilesHost(1, host, "")}
	if !m.files.panes[0].pickingHost() {
		cmds = append(cmds, m.refreshFilesPane(0))
	}
	return tea.Batch(cmds...)
}

func (p *filesPane) clearMarks() {
	p.marked = map[string]struct{}{}
	p.rangeAnchor = nil
}

func (p *filesPane) selectedPaths() []string {
	if len(p.marked) > 0 {
		out := make([]string, 0, len(p.marked))
		for path := range p.marked {
			out = append(out, path)
		}
		return out
	}
	if p.cursor >= 0 && p.cursor < len(p.entries) {
		return []string{p.entries[p.cursor].Path}
	}
	return nil
}

func (p *filesPane) selectedEntry() (files.Entry, bool) {
	if p.cursor < 0 || p.cursor >= len(p.entries) {
		return files.Entry{}, false
	}
	return p.entries[p.cursor], true
}

func (p *filesPane) clamp() {
	if len(p.entries) == 0 {
		p.cursor = 0
		p.offset = 0
		return
	}
	if p.cursor >= len(p.entries) {
		p.cursor = len(p.entries) - 1
	}
	if p.cursor < 0 {
		p.cursor = 0
	}
}

func (p *filesPane) ensureVisible(height int) {
	if height <= 0 || len(p.entries) == 0 {
		p.offset = 0
		return
	}
	if p.cursor < p.offset {
		p.offset = p.cursor
	}
	if p.cursor >= p.offset+height {
		p.offset = p.cursor - height + 1
	}
	if p.offset < 0 {
		p.offset = 0
	}
}

func (p *filesPane) connected() bool {
	return p.kind == filesPaneRemote && p.session != nil
}

func (p *filesPane) pickingHost() bool {
	return p.kind == filesPaneRemote && p.session == nil && !p.disconnected
}

// pickerHeader is the line above the host list. An idle picker has none.
// A search shows the query, and a connect in progress shows the host name.
func (p *filesPane) pickerHeader() string {
	if !p.pickingHost() {
		return ""
	}
	if p.connecting {
		return p.alias
	}
	if p.hostSearch == "" {
		return ""
	}
	title := "/" + strings.TrimPrefix(p.hostSearch, "\x00")
	if strings.HasPrefix(p.hostSearch, "\x00") {
		title += "█"
	}
	return title
}

func filesPickerListHeight(pane *filesPane, height int) int {
	if pane.pickerHeader() != "" {
		return max(1, height-1)
	}
	return max(1, height)
}

func (p *filesPane) closeSession() {
	if p.connectCancel != nil {
		p.connectCancel()
		p.connectCancel = nil
	}
	// Invalidate in-flight connect results so a late success cannot reattach.
	p.connectGen++
	if p.session != nil {
		_ = p.session.Close()
		p.session = nil
	}
	p.alias = ""
	p.connecting = false
	p.disconnected = false
	p.reconnectPath = ""
	p.cwd = ""
	p.entries = nil
	p.cursor = 0
	p.err = ""
	p.clearMarks()
}

func (m *App) filesFocusedPane() *filesPane {
	return &m.files.panes[m.files.focus]
}

func (m *App) filesOtherPane() *filesPane {
	return &m.files.panes[1-m.files.focus]
}

func (m *App) filesEndpoint(pane *filesPane) files.Endpoint {
	if pane.kind == filesPaneLocal {
		return files.Endpoint{}
	}
	return files.Endpoint{Session: pane.session}
}

func (m *App) renderFiles(s styleSet) string {
	m.initFilesState()
	if m.files.preview.active {
		return m.renderFilesPreview(s)
	}
	layout := m.panelLayout()
	left := m.renderFilesSide(s, 0, layout.listHeight, layout.listWidth)
	right := m.renderFilesSide(s, 1, layout.detailHeight, layout.detailWidth)
	if layout.mobile {
		rule := s.rule.Render(strings.Repeat("─", layout.listWidth))
		return left + "\n" + rule + "\n" + right
	}
	divider := s.rule.Render(strings.TrimSuffix(strings.Repeat("│\n", layout.bodyHeight), "\n"))
	return lipgloss.JoinHorizontal(lipgloss.Top,
		lipgloss.NewStyle().Width(layout.listWidth).Height(layout.listHeight).Render(left),
		divider,
		lipgloss.NewStyle().Width(layout.detailWidth).Height(layout.detailHeight).Render(right),
	)
}

func (m *App) renderFilesSide(s styleSet, index, height, width int) string {
	pane := &m.files.panes[index]
	focused := m.files.focus == index
	if pane.pickingHost() {
		return m.renderFilesHostPicker(s, pane, focused, height, width)
	}
	return m.renderFilesBrowser(s, pane, focused, height-1, width)
}

func filesPaneTone(s styleSet, pane *filesPane, focused bool) lipgloss.Style {
	color := "#94A3B8" // slate local
	switch {
	case pane.connected():
		color = "#14B8A6" // teal connected
	case pane.kind == filesPaneRemote:
		color = "#D97706" // amber host picker
	}
	style := lipgloss.NewStyle().Foreground(lipgloss.Color(color))
	if focused {
		style = style.Bold(true)
	}
	return style
}

func (m *App) renderFilesBrowser(s styleSet, pane *filesPane, focused bool, listHeight, width int) string {
	var b strings.Builder
	tone := filesPaneTone(s, pane, focused)
	label := "local"
	if pane.kind == filesPaneRemote {
		label = pane.alias
	}
	if pane.pathEdit {
		b.WriteString("  " + tone.Render(label) + "  " + pane.pathInput.View() + "\n")
	} else {
		header := label
		if pane.cwd != "" {
			header = label + "  " + truncate(pane.cwd, max(8, width-len(label)-4))
		}
		if focused && m.files.jump.active {
			header += "  f›" + m.files.jump.query
			if m.files.jump.query == "" {
				header += "█"
			} else {
				header += "█"
			}
		}
		marker := " "
		if focused {
			marker = "›"
		}
		b.WriteString(marker + " " + tone.Render(header) + "\n")
	}
	if pane.err != "" {
		b.WriteString("  " + s.error.Render(pane.err) + "\n")
		return b.String()
	}
	if focused && m.files.chmod.active {
		b.WriteString(m.renderFilesChmod(s, width))
		return b.String()
	}
	if focused && m.files.info {
		b.WriteString(m.renderFilesInfo(s, pane, width))
		return b.String()
	}
	if len(pane.entries) == 0 && (pane.loading || pane.connecting) {
		b.WriteString("  " + s.muted.Render("Loading…") + "\n")
	} else if len(pane.entries) == 0 {
		b.WriteString("  " + s.muted.Render("Empty · a new folder · / jump") + "\n")
	} else {
		jumping := focused && m.files.jump.active
		pane.ensureVisible(max(1, listHeight-1))
		end := min(len(pane.entries), pane.offset+max(1, listHeight-1))
		for i := pane.offset; i < end; i++ {
			entry := pane.entries[i]
			match := !jumping || filesFuzzyMatch(entry.Name, m.files.jump.query)
			prefix := "  "
			if jumping {
				if lab, ok := m.files.jump.labelFor(i); ok && match {
					prefix = lab + " "
				} else {
					prefix = "  "
				}
			} else if _, marked := pane.marked[entry.Path]; marked {
				prefix = " •"
			}
			name := entry.Name
			if entry.IsDir {
				name += "/"
			}
			line := prefix + " " + name
			switch {
			case jumping && !match:
				b.WriteString(s.muted.Width(width).Render(truncate(line, width)) + "\n")
			case jumping && match:
				b.WriteString(s.value.Bold(true).Width(width).Render(truncate(line, width)) + "\n")
			case focused && i == pane.cursor:
				b.WriteString(s.selected.Width(width).Render(truncate(line, width)) + "\n")
			default:
				b.WriteString(s.value.Width(width).Render(truncate(line, width)) + "\n")
			}
		}
	}
	return b.String()
}

func (j filesJump) labelFor(index int) (string, bool) {
	for lab, idx := range j.labels {
		if idx == index {
			return lab, true
		}
	}
	return "", false
}

func (m *App) renderFilesHostPicker(s styleSet, pane *filesPane, focused bool, height, width int) string {
	var b strings.Builder
	if header := pane.pickerHeader(); header != "" {
		tone := filesPaneTone(s, pane, focused)
		marker := " "
		if focused {
			marker = "›"
		}
		b.WriteString(marker + " " + tone.Render(header) + "\n")
	}
	if pane.connecting {
		b.WriteString("  " + s.muted.Render("Connecting…") + "\n")
		return b.String()
	}
	rows := m.filesPickerRows(pane)
	if pane.hostCursor >= len(rows) {
		pane.hostCursor = len(rows) - 1
	}
	if pane.hostCursor < 0 {
		pane.hostCursor = 0
	}
	listHeight := filesPickerListHeight(pane, height)
	offset := 0
	if pane.hostCursor >= listHeight {
		offset = pane.hostCursor - listHeight + 1
	}
	end := min(len(rows), offset+listHeight)
	query := m.filesPickerQuery(pane)
	syncErrors := m.syncGroupErrors()
	for i := offset; i < end; i++ {
		b.WriteString(m.renderFilesPickerLine(s, rows[i], focused && i == pane.hostCursor, width, query, syncErrors) + "\n")
	}
	return b.String()
}

func (m *App) updateFilesKeys(key string) (tea.Model, tea.Cmd) {
	m.initFilesState()
	if m.files.chmod.active {
		return m.updateFilesChmod(key)
	}
	if m.files.preview.active {
		return m.updateFilesPreview(key)
	}
	if m.files.info {
		return m.updateFilesInfo(key)
	}
	pane := m.filesFocusedPane()
	if pane.connecting {
		switch key {
		case "esc", "x":
			pane.connectGen++
			if pane.connectCancel != nil {
				pane.connectCancel()
				pane.connectCancel = nil
			}
			pane.connecting = false
			if pane.reconnectPath != "" {
				pane.kind = filesPaneRemote
				pane.disconnected = true
				pane.cwd = pane.reconnectPath
				pane.err = filesLostHint
				return m, m.setNotice("Connect cancelled")
			}
			return m, m.setNotice("Connect cancelled")
		}
		return m, nil
	}
	if m.files.jump.active {
		return m.updateFilesJump(key)
	}
	if pane.pathEdit {
		return m.updateFilesPathEdit(key, pane)
	}
	if pane.pickingHost() && strings.HasPrefix(pane.hostSearch, "\x00") {
		return m.updateFilesHostSearch(key, pane)
	}

	switch key {
	case "tab":
		m.files.focus = 1 - m.files.focus
		return m, nil
	case "w":
		m.files.panes[0], m.files.panes[1] = m.files.panes[1], m.files.panes[0]
		m.files.focus = 1 - m.files.focus
		return m, nil
	case "L":
		return m, m.setFilesPaneLocal(m.files.focus)
	case "R":
		return m, m.setFilesPaneRemote(m.files.focus)
	case "f":
		return m.beginFilesJump()
	case "esc":
		if len(pane.marked) > 0 || pane.rangeAnchor != nil {
			pane.clearMarks()
			return m, m.setNotice("Cleared selection")
		}
		if pane.connected() {
			return m, m.disconnectFilesPane(m.files.focus)
		}
		m.clearFilesOverlays()
		m.section, m.cursor, m.search = hostsSection, 0, ""
		return m, nil
	case "up", "k":
		return m.moveFilesCursor(-1)
	case "down", "j":
		return m.moveFilesCursor(1)
	case "home", "g":
		return m.moveFilesCursorHome()
	case "end", "G":
		return m.moveFilesCursorEnd()
	case "enter":
		return m.activateFilesSelection()
	case "l":
		return m.enterFilesDirectory()
	case "o":
		return m.openFilesPreview()
	case "left", "backspace", "h", "ctrl+h":
		if pane.pickingHost() {
			return m.filesPickerLeft()
		}
		return m.filesParent()
	case "right":
		return m.enterFilesDirectory()
	case "space":
		if pane.pickingHost() {
			return m.filesPickerToggle()
		}
		return m.toggleFilesMark()
	case "v":
		return m.toggleFilesRange()
	case ".":
		if pane.pickingHost() {
			return m, nil
		}
		pane.showHidden = !pane.showHidden
		return m, m.refreshFilesPane(m.files.focus)
	case "ctrl+f":
		if pane.pickingHost() {
			pane.hostSearch = "\x00"
			pane.hostCursor = 0
			return m, nil
		}
		return m.beginFilesPathEdit()
	case "a":
		return m.openFilesMkdirForm()
	case "r":
		return m.openFilesRenameForm()
	case "d":
		return m.openFilesDeleteForm()
	case "p":
		return m.openFilesChmodMenu()
	case "i":
		return m.openFilesInfo()
	case "c":
		return m.startFilesTransfer(false)
	case "m":
		return m.startFilesTransfer(true)
	case "t":
		return m.filesOpenShell()
	case "D":
		return m, m.returnFilesPaneToPicker(m.files.focus)
	}
	return m, nil
}

func (m *App) filesTyping() bool {
	if m.section != filesSection || !m.files.ready {
		return false
	}
	if m.files.chmod.active {
		return true
	}
	if m.files.preview.active {
		return true
	}
	if m.files.info {
		return true
	}
	if m.files.jump.active {
		return true
	}
	pane := m.filesFocusedPane()
	if pane.connecting {
		return true
	}
	if pane.pathEdit {
		return true
	}
	if pane.pickingHost() && strings.HasPrefix(pane.hostSearch, "\x00") {
		return true
	}
	return false
}

func (m *App) updateFilesPathEdit(key string, pane *filesPane) (tea.Model, tea.Cmd) {
	// Retained for tests that drive path edit with string keys.
	switch key {
	case "esc":
		pane.pathEdit = false
		pane.pathInput.Blur()
		return m, nil
	case "enter":
		return m.commitFilesPathEdit(pane)
	case "space":
		return m.updateFilesPathInputMsg(pane, tea.KeyPressMsg(tea.Key{Code: tea.KeySpace, Text: " "}))
	default:
		if len([]rune(key)) == 1 {
			return m.updateFilesPathInputMsg(pane, tea.KeyPressMsg(tea.Key{Text: key}))
		}
		return m.updateFilesPathInputMsg(pane, tea.KeyPressMsg(tea.Key{Text: key}))
	}
}

func (m *App) commitFilesPathEdit(pane *filesPane) (tea.Model, tea.Cmd) {
	value := strings.TrimSpace(pane.pathInput.Value())
	pane.pathEdit = false
	pane.pathInput.Blur()
	if value == "" {
		return m, nil
	}
	if pane.kind == filesPaneLocal {
		cleaned, err := files.CleanLocal(value)
		if err != nil {
			pane.err = err.Error()
			return m, nil
		}
		pane.cwd = cleaned
	} else {
		cleaned, err := files.CleanRemote(value)
		if err != nil {
			pane.err = err.Error()
			return m, nil
		}
		pane.cwd = cleaned
	}
	pane.clearMarks()
	return m, m.refreshFilesPane(m.files.focus)
}

func (m *App) updateFilesPathInputMsg(pane *filesPane, msg tea.Msg) (tea.Model, tea.Cmd) {
	if key, ok := msg.(tea.KeyPressMsg); ok {
		switch key.String() {
		case "esc":
			pane.pathEdit = false
			pane.pathInput.Blur()
			return m, nil
		case "enter":
			return m.commitFilesPathEdit(pane)
		}
	}
	var cmd tea.Cmd
	pane.pathInput, cmd = pane.pathInput.Update(msg)
	return m, cmd
}

func (m *App) updateFilesHostSearch(key string, pane *filesPane) (tea.Model, tea.Cmd) {
	query := strings.TrimPrefix(pane.hostSearch, "\x00")
	switch key {
	case "enter":
		pane.hostSearch = query
		return m.activateFilesSelection()
	case "esc":
		pane.hostSearch = ""
	case "backspace", "ctrl+h":
		if len(query) > 0 {
			runes := []rune(query)
			query = string(runes[:len(runes)-1])
		}
		pane.hostSearch = "\x00" + query
		pane.hostCursor = 0
	case "space":
		pane.hostSearch = "\x00" + query + " "
		pane.hostCursor = 0
	default:
		if len([]rune(key)) == 1 {
			pane.hostSearch = "\x00" + query + key
			pane.hostCursor = 0
		}
	}
	return m, nil
}

func (m *App) beginFilesPathEdit() (tea.Model, tea.Cmd) {
	pane := m.filesFocusedPane()
	if pane.pickingHost() || pane.disconnected {
		return m, nil
	}
	pane.pathEdit = true
	pane.pathInput.SetWidth(max(20, m.terminalWidth()/2-4))
	pane.pathInput.SetValue(pane.cwd)
	pane.pathInput.SetCursor(len([]rune(pane.cwd)))
	pane.pathInput.Focus()
	return m, nil
}

func (m *App) moveFilesCursor(delta int) (tea.Model, tea.Cmd) {
	pane := m.filesFocusedPane()
	if pane.pickingHost() {
		rows := m.filesPickerRows(pane)
		pane.hostCursor += delta
		if pane.hostCursor < 0 {
			pane.hostCursor = 0
		}
		if pane.hostCursor >= len(rows) {
			pane.hostCursor = len(rows) - 1
		}
		return m, nil
	}
	pane.cursor += delta
	pane.clamp()
	return m, nil
}

func (m *App) moveFilesCursorHome() (tea.Model, tea.Cmd) {
	pane := m.filesFocusedPane()
	if pane.pickingHost() {
		pane.hostCursor = 0
		return m, nil
	}
	pane.cursor = 0
	pane.clamp()
	return m, nil
}

func (m *App) moveFilesCursorEnd() (tea.Model, tea.Cmd) {
	pane := m.filesFocusedPane()
	if pane.pickingHost() {
		rows := m.filesPickerRows(pane)
		if len(rows) > 0 {
			pane.hostCursor = len(rows) - 1
		}
		return m, nil
	}
	if len(pane.entries) > 0 {
		pane.cursor = len(pane.entries) - 1
	}
	pane.clamp()
	return m, nil
}

func (m *App) activateFilesSelection() (tea.Model, tea.Cmd) {
	pane := m.filesFocusedPane()
	if pane.pickingHost() {
		return m.activateFilesPicker()
	}
	entry, ok := pane.selectedEntry()
	if !ok {
		return m, nil
	}
	if !entry.IsDir {
		return m.openFilesPreview()
	}
	return m.enterFilesDirectory()
}

func (m *App) enterFilesDirectory() (tea.Model, tea.Cmd) {
	pane := m.filesFocusedPane()
	if pane.disconnected {
		return m, nil
	}
	if pane.pickingHost() {
		return m.expandFilesPickerRow()
	}
	entry, ok := pane.selectedEntry()
	if !ok || !entry.IsDir {
		return m, nil
	}
	pane.cwd = entry.Path
	pane.cursor = 0
	pane.clearMarks()
	return m, m.refreshFilesPane(m.files.focus)
}

func (m *App) filesParent() (tea.Model, tea.Cmd) {
	pane := m.filesFocusedPane()
	if pane.pickingHost() || pane.disconnected {
		return m, nil
	}
	var parent string
	var err error
	if pane.kind == filesPaneLocal {
		parent, err = files.ParentLocal(pane.cwd)
	} else {
		parent, err = files.ParentRemote(pane.cwd)
	}
	if err != nil || parent == pane.cwd {
		return m, nil
	}
	pane.cwd = parent
	pane.cursor = 0
	pane.clearMarks()
	return m, m.refreshFilesPane(m.files.focus)
}

func (m *App) toggleFilesMark() (tea.Model, tea.Cmd) {
	pane := m.filesFocusedPane()
	if pane.pickingHost() {
		return m, nil
	}
	entry, ok := pane.selectedEntry()
	if !ok {
		return m, nil
	}
	if _, exists := pane.marked[entry.Path]; exists {
		delete(pane.marked, entry.Path)
	} else {
		pane.marked[entry.Path] = struct{}{}
	}
	if pane.cursor+1 < len(pane.entries) {
		pane.cursor++
	}
	return m, nil
}

func (m *App) toggleFilesRange() (tea.Model, tea.Cmd) {
	pane := m.filesFocusedPane()
	if pane.pickingHost() || len(pane.entries) == 0 {
		return m, nil
	}
	if pane.rangeAnchor == nil {
		anchor := pane.cursor
		pane.rangeAnchor = &anchor
		pane.marked[pane.entries[pane.cursor].Path] = struct{}{}
		return m, m.setNotice("Range start")
	}
	start, end := *pane.rangeAnchor, pane.cursor
	if start > end {
		start, end = end, start
	}
	for i := start; i <= end && i < len(pane.entries); i++ {
		pane.marked[pane.entries[i].Path] = struct{}{}
	}
	pane.rangeAnchor = nil
	return m, m.setNotice(fmt.Sprintf("Marked %d", end-start+1))
}

func (m *App) filesPaneAt(x, y int) (index, relY int, ok bool) {
	layout := m.panelLayout()
	if layout.mobile {
		switch {
		case y >= layout.listTop && y < layout.listTop+layout.listHeight:
			return 0, y - layout.listTop, true
		case y >= layout.detailTop && y < layout.detailTop+layout.detailHeight:
			return 1, y - layout.detailTop, true
		}
		return 0, 0, false
	}
	if y < layout.listTop || y >= layout.listTop+layout.listHeight {
		return 0, 0, false
	}
	relY = y - layout.listTop
	switch {
	case x >= 0 && x < layout.listWidth:
		return 0, relY, true
	case x >= layout.listWidth && x < layout.listWidth+layout.detailWidth:
		return 1, relY, true
	}
	return 0, 0, false
}

func (m *App) filesSideHeight(paneIndex int) int {
	layout := m.panelLayout()
	if paneIndex == 1 {
		return layout.detailHeight
	}
	return layout.listHeight
}

// filesRowAt maps a pane-relative row to a list index. header is true for the
// path/title line. ok is false for empty padding, errors, or out-of-range rows.
func (m *App) filesRowAt(paneIndex, relY int) (index int, header, ok bool) {
	if paneIndex < 0 || paneIndex > 1 || relY < 0 {
		return 0, false, false
	}
	sideHeight := m.filesSideHeight(paneIndex)
	if relY >= sideHeight {
		return 0, false, false
	}
	pane := &m.files.panes[paneIndex]
	if pane.err != "" || pane.loading || pane.connecting {
		return 0, false, false
	}
	if pane.pickingHost() {
		if pane.pickerHeader() != "" {
			if relY == 0 {
				return 0, true, true
			}
			relY--
		}
		rows := m.filesPickerRows(pane)
		listHeight := filesPickerListHeight(pane, sideHeight)
		offset := 0
		if pane.hostCursor >= listHeight {
			offset = pane.hostCursor - listHeight + 1
		}
		if relY >= listHeight {
			return 0, false, false
		}
		idx := offset + relY
		if idx < 0 || idx >= len(rows) {
			return 0, false, false
		}
		return idx, false, true
	}
	if relY == 0 {
		return 0, true, true
	}
	// Match renderFilesBrowser: listHeight arg is sideHeight-1.
	listHeight := sideHeight - 1
	visible := max(1, listHeight-1)
	pane.ensureVisible(visible)
	idx := pane.offset + relY - 1
	if idx < 0 || idx >= len(pane.entries) || relY-1 >= visible {
		return 0, false, false
	}
	return idx, false, true
}

func (m *App) updateFilesMouse(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	m.initFilesState()
	if m.files.preview.active {
		m.closeFilesPreview()
		return m, nil
	}
	mouse := msg.Mouse()
	paneIndex, relY, hit := m.filesPaneAt(mouse.X, mouse.Y)
	if !hit {
		return m, nil
	}
	pane := &m.files.panes[paneIndex]
	if pane.connecting || pane.pathEdit {
		return m, nil
	}
	if m.files.chmod.active || m.files.info {
		m.clearFilesOverlays()
		if paneIndex == m.files.focus && relY > 0 {
			// Dismiss overlay; do not also treat as a row activation.
			return m, nil
		}
	}
	if m.files.jump.active && paneIndex != m.files.focus {
		m.files.jump = filesJump{}
	}

	wasFocused := m.files.focus == paneIndex
	m.files.focus = paneIndex

	row, header, ok := m.filesRowAt(paneIndex, relY)
	if header {
		if !wasFocused {
			return m, nil
		}
		if pane.pickingHost() {
			pane.hostSearch = "\x00"
			pane.hostCursor = 0
			return m, nil
		}
		return m.beginFilesPathEdit()
	}
	if !ok {
		return m, nil
	}

	if m.files.jump.active {
		m.files.jump = filesJump{}
	}

	if pane.pickingHost() {
		if wasFocused && pane.hostCursor == row {
			return m.activateFilesSelection()
		}
		pane.hostCursor = row
		return m, nil
	}

	if wasFocused && pane.cursor == row {
		return m.activateFilesSelection()
	}
	pane.cursor = row
	pane.clamp()
	return m, nil
}

func (m *App) updateFilesMouseWheel(msg tea.MouseWheelMsg) (tea.Model, tea.Cmd) {
	if m.files.preview.active {
		switch msg.Mouse().Button {
		case tea.MouseWheelUp:
			m.scrollFilesPreview(-3)
		case tea.MouseWheelDown:
			m.scrollFilesPreview(3)
		}
		return m, nil
	}
	if m.files.chmod.active {
		return m, nil
	}
	mouse := msg.Mouse()
	if index, _, ok := m.filesPaneAt(mouse.X, mouse.Y); ok {
		m.files.focus = index
	}
	if m.files.info {
		switch mouse.Button {
		case tea.MouseWheelUp:
			return m.moveFilesCursor(-1)
		case tea.MouseWheelDown:
			return m.moveFilesCursor(1)
		}
		return m, nil
	}
	switch mouse.Button {
	case tea.MouseWheelUp:
		return m.moveFilesCursor(-1)
	case tea.MouseWheelDown:
		return m.moveFilesCursor(1)
	}
	return m, nil
}

func (m *App) filesActivity() string {
	if m.section != filesSection {
		return ""
	}
	m.initFilesState()
	if m.files.preview.active && m.files.preview.loading {
		return "loading…"
	}
	if m.files.transfer.active {
		return m.filesTransferActivity()
	}
	if m.filesFocusedPane().connecting {
		return "connecting…"
	}
	return ""
}

func (m *App) filesTransferActivity() string {
	t := m.files.transfer
	verb := "copy"
	if t.move {
		verb = "move"
	}
	if t.preparing && t.total == 0 && t.bytes == 0 && t.name == "" {
		return verb + "… preparing · x cancel"
	}
	var b strings.Builder
	b.WriteString(verb)
	if pct, ok := t.percent(); ok {
		b.WriteByte(' ')
		b.WriteString(transferBar(pct))
		fmt.Fprintf(&b, " %d%%", pct)
	}
	if t.total > 0 {
		fmt.Fprintf(&b, " · %d/%d", t.done, t.total)
	}
	if t.bytes > 0 {
		b.WriteString(" · ")
		b.WriteString(formatByteCount(t.bytes))
	}
	if rate := t.bytesPerSecond(); rate > 0 {
		b.WriteString(" · ")
		b.WriteString(formatByteCount(rate))
		b.WriteString("/s")
	}
	if eta, ok := t.eta(); ok {
		b.WriteString(" · ")
		b.WriteString(formatTransferETA(eta))
	}
	if t.name != "" {
		b.WriteString(" · ")
		b.WriteString(truncate(t.name, 18))
	}
	if n := len(t.queue); n > 0 {
		fmt.Fprintf(&b, " · +%d", n)
	}
	b.WriteString(" · x cancel")
	return b.String()
}

func (t *filesTransfer) noteSample(now time.Time, n int64) {
	if len(t.samples) > 0 && !t.lastSample.IsZero() && now.Sub(t.lastSample) < 200*time.Millisecond {
		t.samples[len(t.samples)-1].bytes = n
		return
	}
	t.samples = append(t.samples, transferSample{at: now, bytes: n})
	t.lastSample = now
	cutoff := now.Add(-5 * time.Second)
	drop := 0
	for drop+1 < len(t.samples) && t.samples[drop+1].at.Before(cutoff) {
		drop++
	}
	if drop > 0 {
		t.samples = append([]transferSample(nil), t.samples[drop:]...)
	}
}

func (t filesTransfer) bytesPerSecond() int64 {
	if len(t.samples) < 2 {
		return 0
	}
	first := t.samples[0]
	last := t.samples[len(t.samples)-1]
	dt := last.at.Sub(first.at).Seconds()
	if dt <= 0 {
		return 0
	}
	delta := last.bytes - first.bytes
	if delta <= 0 {
		return 0
	}
	return int64(float64(delta) / dt)
}

func (t filesTransfer) percent() (int, bool) {
	if !t.walkDone {
		return 0, false
	}
	var pct int
	switch {
	case t.bytesFound > 0:
		pct = int(t.bytes * 100 / t.bytesFound)
	case t.total > 0:
		pct = t.done * 100 / t.total
	default:
		return 0, false
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct, true
}

func (t filesTransfer) eta() (time.Duration, bool) {
	if !t.walkDone || t.bytesFound <= t.bytes {
		return 0, false
	}
	rate := t.bytesPerSecond()
	if rate <= 0 {
		return 0, false
	}
	remain := t.bytesFound - t.bytes
	return time.Duration(float64(remain) / float64(rate) * float64(time.Second)), true
}

func transferBar(pct int) string {
	const width = 8
	filled := pct * width / 100
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	return strings.Repeat("▰", filled) + strings.Repeat("▱", width-filled)
}

func formatTransferETA(d time.Duration) string {
	if d < time.Second {
		return "<1s"
	}
	seconds := int(d.Round(time.Second) / time.Second)
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	if seconds < 3600 {
		return fmt.Sprintf("%dm", seconds/60)
	}
	hours := seconds / 3600
	minutes := (seconds % 3600) / 60
	if minutes == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh%dm", hours, minutes)
}

func formatByteCount(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	if n < 1024*1024*1024 {
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1024*1024*1024))
}

var filesJumpLabels = []string{
	"a", "s", "d", "g", "h", "j", "k", "w", "e", "r", "t", "y", "u", "i", "o", "p", "z", "x", "c", "v", "b", "n", "m",
}

func filesFuzzyMatch(name, query string) bool {
	if query == "" {
		return false
	}
	name = strings.ToLower(name)
	query = strings.ToLower(query)
	ni := 0
	for qi := 0; qi < len(query); qi++ {
		found := false
		for ; ni < len(name); ni++ {
			if name[ni] == query[qi] {
				ni++
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// filesFuzzyContinuations returns keys that could still extend query for name.
func filesFuzzyContinuations(name, query string) map[string]bool {
	out := map[string]bool{}
	lower := strings.ToLower(name)
	seen := map[byte]bool{}
	for i := 0; i < len(lower); i++ {
		c := lower[i]
		if c < 'a' || c > 'z' || seen[c] {
			continue
		}
		seen[c] = true
		ch := string(c)
		if filesFuzzyMatch(name, query+ch) {
			out[ch] = true
		}
	}
	return out
}

func (m *App) filesJumpMatches() []int {
	pane := m.filesFocusedPane()
	out := make([]int, 0)
	for i, entry := range pane.entries {
		if filesFuzzyMatch(entry.Name, m.files.jump.query) {
			out = append(out, i)
		}
	}
	return out
}

func (m *App) beginFilesJump() (tea.Model, tea.Cmd) {
	pane := m.filesFocusedPane()
	if pane.pickingHost() || len(pane.entries) == 0 {
		return m, nil
	}
	m.files.jump = filesJump{active: true, query: "", labels: map[string]int{}}
	return m, nil
}

func (m *App) clearFilesJump() {
	m.files.jump = filesJump{}
}

func (m *App) rebuildFilesJumpLabels() {
	pane := m.filesFocusedPane()
	m.files.jump.labels = map[string]int{}
	if m.files.jump.query == "" {
		return
	}
	matches := m.filesJumpMatches()
	reserved := map[string]bool{}
	for _, index := range matches {
		for ch := range filesFuzzyContinuations(pane.entries[index].Name, m.files.jump.query) {
			reserved[ch] = true
		}
	}
	labelIdx := 0
	for _, index := range matches {
		for labelIdx < len(filesJumpLabels) && reserved[filesJumpLabels[labelIdx]] {
			labelIdx++
		}
		if labelIdx >= len(filesJumpLabels) {
			break
		}
		m.files.jump.labels[filesJumpLabels[labelIdx]] = index
		labelIdx++
	}
}

// applyFilesJumpQuery rebuilds labels and auto-jumps when only one match remains.
func (m *App) applyFilesJumpQuery() (jumped bool) {
	pane := m.filesFocusedPane()
	matches := m.filesJumpMatches()
	if len(matches) == 1 {
		pane.cursor = matches[0]
		pane.clamp()
		m.clearFilesJump()
		return true
	}
	m.rebuildFilesJumpLabels()
	if len(matches) > 0 {
		pane.cursor = matches[0]
		pane.clamp()
	}
	return false
}

func (m *App) updateFilesJump(key string) (tea.Model, tea.Cmd) {
	pane := m.filesFocusedPane()
	switch key {
	case "esc":
		m.clearFilesJump()
		return m, nil
	case "enter":
		matches := m.filesJumpMatches()
		if len(matches) > 0 {
			pane.cursor = matches[0]
			pane.clamp()
			m.clearFilesJump()
		}
		return m, nil
	case "backspace", "ctrl+h":
		if m.files.jump.query == "" {
			m.clearFilesJump()
			return m, nil
		}
		runes := []rune(m.files.jump.query)
		m.files.jump.query = string(runes[:len(runes)-1])
		m.applyFilesJumpQuery()
		return m, nil
	}
	if len([]rune(key)) != 1 {
		return m, nil
	}

	// Shown labels always jump. Labels never use keys that could continue the query.
	if index, ok := m.files.jump.labels[key]; ok {
		pane.cursor = index
		pane.clamp()
		m.clearFilesJump()
		return m, nil
	}

	extended := m.files.jump.query + key
	hasMatch := false
	for _, entry := range pane.entries {
		if filesFuzzyMatch(entry.Name, extended) {
			hasMatch = true
			break
		}
	}
	if !hasMatch {
		return m, nil
	}
	m.files.jump.query = extended
	m.applyFilesJumpQuery()
	return m, nil
}
