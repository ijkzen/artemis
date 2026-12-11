// Package icons is the shared client's vendored Lucide icon set, rendered
// with ui.Icon. Each
// file is Lucide v0.525.0, ISC licensed; the license notice at the top of
// every file travels with it.
package icons

import (
	"embed"

	"github.com/egoist/mygo/ui"
)

//go:embed *.svg
var files embed.FS

var (
	// Send is the send action.
	Send = mustIcon("send.svg")
	// Square is the stop action.
	Square = mustIcon("square.svg")
	// Paperclip is the attachments action.
	Paperclip = mustIcon("paperclip.svg")
	// Command is the slash-commands action.
	Command = mustIcon("command.svg")
	// Bot is the agent picker.
	Bot = mustIcon("bot.svg")
	// CPU is the model picker.
	CPU = mustIcon("cpu.svg")
	// Settings is the settings action.
	Settings = mustIcon("settings.svg")
	// PanelRight toggles the right context panel.
	PanelRight = mustIcon("panel-right.svg")
	// PanelLeft toggles the sidebar.
	PanelLeft = mustIcon("panel-left.svg")
	// Terminal opens the terminal drawer.
	Terminal = mustIcon("terminal.svg")
	// Bell is pending asks: approvals and questions.
	Bell = mustIcon("bell.svg")
	// ArrowDown is the jump-to-latest pill.
	ArrowDown = mustIcon("arrow-down.svg")
	// ArrowLeft is the back action.
	ArrowLeft = mustIcon("arrow-left.svg")
	// ArrowUp is the parent-folder action.
	ArrowUp = mustIcon("arrow-up.svg")
	// Folder is a collapsed project.
	Folder = mustIcon("folder.svg")
	// FolderOpen is an expanded project.
	FolderOpen = mustIcon("folder-open.svg")
	// House is the home folder.
	House = mustIcon("house.svg")
	// Eye shows hidden entries.
	Eye = mustIcon("eye.svg")
	// EyeOff hides hidden entries.
	EyeOff = mustIcon("eye-off.svg")
	// ChevronRight is a collapsed section.
	ChevronRight = mustIcon("chevron-right.svg")
	// ChevronDown is an expanded section.
	ChevronDown = mustIcon("chevron-down.svg")
	// Close is a dismiss action.
	Close = mustIcon("x.svg")
	// Server is a registry server.
	Server = mustIcon("server.svg")
	// Plus is an add action.
	Plus = mustIcon("plus.svg")
	// Search is the session filter.
	Search = mustIcon("search.svg")
	// ListChecks is the todo list.
	ListChecks = mustIcon("list-checks.svg")
	// GitBranch is the changes list.
	GitBranch = mustIcon("git-branch.svg")
	// File is the workspace file tree.
	File = mustIcon("file.svg")
	// MessageCirclePlus starts a session.
	MessageCirclePlus = mustIcon("message-circle-plus.svg")
	// Ellipsis opens a row's actions.
	Ellipsis = mustIcon("ellipsis.svg")
	// Info marks an explanation or a state the user should read.
	Info = mustIcon("info.svg")
)

// mustIcon parses one embedded Lucide file; a broken icon is a build bug.
func mustIcon(name string) *ui.SVG {
	data, err := files.ReadFile(name)
	if err != nil {
		panic("icons: read " + name + ": " + err.Error())
	}
	return ui.MustParseSVG(data)
}

// Get returns the icon named, for the settings' and trays' data-driven
// views.
func Get(name string) (*ui.SVG, bool) {
	switch name {
	case "send":
		return Send, true
	case "square":
		return Square, true
	case "paperclip":
		return Paperclip, true
	case "command":
		return Command, true
	case "bot":
		return Bot, true
	case "cpu":
		return CPU, true
	case "settings":
		return Settings, true
	case "panel-right":
		return PanelRight, true
	case "terminal":
		return Terminal, true
	case "bell":
		return Bell, true
	case "arrow-down":
		return ArrowDown, true
	case "arrow-left":
		return ArrowLeft, true
	case "arrow-up":
		return ArrowUp, true
	case "folder":
		return Folder, true
	case "folder-open":
		return FolderOpen, true
	case "house":
		return House, true
	case "eye":
		return Eye, true
	case "eye-off":
		return EyeOff, true
	case "chevron-right":
		return ChevronRight, true
	case "chevron-down":
		return ChevronDown, true
	case "x":
		return Close, true
	case "server":
		return Server, true
	case "plus":
		return Plus, true
	case "search":
		return Search, true
	case "list-checks":
		return ListChecks, true
	case "git-branch":
		return GitBranch, true
	case "file":
		return File, true
	case "message-circle-plus":
		return MessageCirclePlus, true
	case "ellipsis":
		return Ellipsis, true
	case "info":
		return Info, true
	}
	return nil, false
}
