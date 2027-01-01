// Package icons is the shared client's vendored Lucide icon set, rendered
// with ui.Icon. Each file is Lucide v0.525.0, ISC licensed, except
// panel-right-collapsed.svg and monitor-activity.svg, which follow ZCode's
// own glyphs on the same frame, and arrow-right.svg, circle.svg, folders.svg,
// files.svg and the settings nav's ten glyphs, whose path data comes from the
// reference's own lucide-react v1.17.0 (these primitives are unchanged
// between the versions); the license notice at the top of every file travels
// with it.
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
	// Check marks the chosen model in the model picker.
	Check = mustIcon("check.svg")
	// Settings is the settings action.
	Settings = mustIcon("settings.svg")
	// PanelRight toggles the right context panel.
	PanelRight = mustIcon("panel-right.svg")
	// PanelRightCollapsed marks the right panel's closed state.
	PanelRightCollapsed = mustIcon("panel-right-collapsed.svg")
	// ChevronsDown opens the side pane's tab overview.
	ChevronsDown = mustIcon("chevrons-down.svg")
	// PanelLeft toggles the sidebar.
	PanelLeft = mustIcon("panel-left.svg")
	// Terminal opens the terminal drawer.
	Terminal = mustIcon("square-terminal.svg")
	// Bell is pending asks: approvals and questions.
	Bell = mustIcon("bell.svg")
	// ArrowDown is the jump-to-latest pill.
	ArrowDown = mustIcon("arrow-down.svg")
	// ArrowLeft is the back action.
	ArrowLeft = mustIcon("arrow-left.svg")
	// ArrowUp is the parent-folder action.
	ArrowUp = mustIcon("arrow-up.svg")
	// ArrowRight is the todo row's in-progress marker.
	ArrowRight = mustIcon("arrow-right.svg")
	// Circle is the todo row's pending marker.
	Circle = mustIcon("circle.svg")
	// Folder is a collapsed project.
	Folder = mustIcon("folder.svg")
	// FolderOpen is an expanded project.
	FolderOpen = mustIcon("folder-open.svg")
	// FolderPlus is the add-folder row in the project folder editor.
	FolderPlus = mustIcon("folder-plus.svg")
	// Folders is the file navigation toggle (ZCode FoldersIcon).
	Folders = mustIcon("folders.svg")
	// Files marks the empty file tree (ZCode Files icon).
	Files = mustIcon("files.svg")
	// House is the home folder.
	House = mustIcon("house.svg")
	// Eye shows hidden entries.
	Eye = mustIcon("eye.svg")
	// EyeOff hides hidden entries.
	EyeOff = mustIcon("eye-off.svg")
	// ChevronRight is a collapsed section.
	ChevronRight = mustIcon("chevron-right.svg")
	// ChevronLeft is the way back to a list.
	ChevronLeft = mustIcon("chevron-left.svg")
	// ChevronDown is an expanded section.
	ChevronDown = mustIcon("chevron-down.svg")
	// ChevronUp steps a numeric value up.
	ChevronUp = mustIcon("chevron-up.svg")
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
	// SquareKanban is the Kanban pane tool icon.
	SquareKanban = mustIcon("square-kanban.svg")
	// ListFilter is the board archive filter action icon.
	ListFilter = mustIcon("list-filter.svg")
	// GitBranch is the changes list.
	GitBranch = mustIcon("git-branch.svg")
	// FileDiff is the review changes action.
	FileDiff = mustIcon("file-diff.svg")
	// File is the workspace file tree.
	File = mustIcon("file.svg")
	// MessageCirclePlus starts a session.
	MessageCirclePlus = mustIcon("message-circle-plus.svg")
	// MessageSquare is the Sessions destination.
	MessageSquare = mustIcon("message-square.svg")
	// Ellipsis opens a row's actions.
	Ellipsis = mustIcon("ellipsis.svg")
	// Info marks an explanation or a state the user should read.
	Info = mustIcon("info.svg")
	// Wrench marks tool-call support.
	Wrench = mustIcon("wrench.svg")
	// Image marks image input support.
	Image = mustIcon("image.svg")
	// Brain marks reasoning support.
	Brain = mustIcon("brain.svg")
	// Type marks text output.
	Type = mustIcon("type.svg")
	// Video marks video input support.
	Video = mustIcon("video.svg")
	// AudioLines marks audio input support.
	AudioLines = mustIcon("audio-lines.svg")
	// FileText marks PDF input support.
	FileText = mustIcon("file-text.svg")
	// CheckCircle marks an available provider or model.
	CheckCircle = mustIcon("check-circle.svg")
	// CircleSlash marks an unavailable provider or model.
	CircleSlash = mustIcon("circle-slash.svg")
	// CircleAlert marks a failed action, as a refused save.
	CircleAlert = mustIcon("circle-alert.svg")
	// CircleHelp marks the question tool's transcript row.
	CircleHelp = mustIcon("circle-help.svg")
	// PauseCircle marks a disabled provider.
	PauseCircle = mustIcon("pause-circle.svg")
	// Pencil is the edit action.
	Pencil = mustIcon("pencil.svg")
	// GripVertical is the queue row's drag handle.
	GripVertical = mustIcon("grip-vertical.svg")
	// Trash is the remove action.
	Trash = mustIcon("trash-2.svg")
	// Layers marks reasoning levels.
	Layers = mustIcon("layers.svg")
	// Archive marks a compacted conversation.
	Archive = mustIcon("archive.svg")
	// Copy copies a row's text.
	Copy = mustIcon("copy.svg")
	// Sparkles marks a loaded skill.
	Sparkles = mustIcon("sparkles.svg")
	// RefreshCw refetches a data view.
	RefreshCw = mustIcon("refresh-cw.svg")
	// ZoomIn steps the attachment lightbox's scale up.
	ZoomIn = mustIcon("zoom-in.svg")
	// ZoomOut steps the attachment lightbox's scale down.
	ZoomOut = mustIcon("zoom-out.svg")
	// TriangleAlert marks the text preview's partial-read banner.
	TriangleAlert = mustIcon("triangle-alert.svg")
	// CircleStop is the activity capsule's stop action.
	CircleStop = mustIcon("circle-stop.svg")
	// MonitorActivity is the activity capsule's fallback icon.
	MonitorActivity = mustIcon("monitor-activity.svg")

	// CalendarClock opens scheduled tasks.
	CalendarClock = mustIcon("calendar-clock.svg")
	// Play runs one scheduled task now.
	Play = mustIcon("play.svg")
	// CirclePlay resumes a paused scheduled task.
	CirclePlay = mustIcon("circle-play.svg")
	// RotateCcw restarts a failed scheduled task.
	RotateCcw = mustIcon("rotate-ccw.svg")
	// Clock marks one scheduled run and its task badge.
	Clock = mustIcon("clock.svg")
	// ExternalLink opens the session a run produced.
	ExternalLink = mustIcon("external-link.svg")

	// Settings2 is the settings nav's General row (ZCode Settings2).
	Settings2 = mustIcon("settings-2.svg")
	// Package is the settings nav's Providers & Models row (ZCode Package).
	Package = mustIcon("package.svg")
	// TerminalCommand is the settings nav's Commands row (ZCode Terminal;
	// SquareTerminal stays the terminal drawer's own glyph).
	TerminalCommand = mustIcon("terminal.svg")
	// WandSparkles is the settings nav's Skills row (ZCode WandSparkles).
	WandSparkles = mustIcon("wand-sparkles.svg")
	// Shield is the settings nav's Permissions row (ZCode Shield).
	Shield = mustIcon("shield.svg")
	// SlidersHorizontal is the settings nav's Config row (ZCode
	// SlidersHorizontal, the agentBehavior glyph).
	SlidersHorizontal = mustIcon("sliders-horizontal.svg")
	// Cable is the settings nav's MCP row (ZCode Cable).
	Cable = mustIcon("cable.svg")
	// Monitor is the theme select's system option (ZCode Monitor).
	Monitor = mustIcon("monitor.svg")
	// Moon is the theme select's dark option (ZCode Moon).
	Moon = mustIcon("moon.svg")
	// Sun is the theme select's light option (ZCode Sun).
	Sun = mustIcon("sun.svg")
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
	case "arrow-right":
		return ArrowRight, true
	case "circle":
		return Circle, true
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
	case "chevron-up":
		return ChevronUp, true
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
	case "message-square":
		return MessageSquare, true
	case "ellipsis":
		return Ellipsis, true
	case "info":
		return Info, true
	case "wrench":
		return Wrench, true
	case "image":
		return Image, true
	case "brain":
		return Brain, true
	case "type":
		return Type, true
	case "video":
		return Video, true
	case "audio-lines":
		return AudioLines, true
	case "file-text":
		return FileText, true
	case "check-circle":
		return CheckCircle, true
	case "circle-slash":
		return CircleSlash, true
	case "pause-circle":
		return PauseCircle, true
	case "pencil":
		return Pencil, true
	case "trash":
		return Trash, true
	case "layers":
		return Layers, true
	case "zoom-in":
		return ZoomIn, true
	case "zoom-out":
		return ZoomOut, true
	case "triangle-alert":
		return TriangleAlert, true
	case "monitor-activity":
		return MonitorActivity, true
	case "calendar-clock":
		return CalendarClock, true
	case "play":
		return Play, true
	case "circle-play":
		return CirclePlay, true
	case "circle-stop":
		return CircleStop, true
	case "rotate-ccw":
		return RotateCcw, true
	case "clock":
		return Clock, true
	case "external-link":
		return ExternalLink, true
	}
	return nil, false
}
