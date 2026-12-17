package clientui

import (
	"sort"
	"strings"

	"github.com/egoist/mygo/ui"

	"github.com/ijkzen/artemis/internal/clienttext"
	"github.com/ijkzen/artemis/internal/clientui/icons"
)

// The slash panel is the composer's `/` trigger panel: the reference renders
// three grouped sections — the workspace's commands, its skills, and the
// agent profiles — each with its own loading and empty row, and keeps one
// flat keyboard selection whose default is the best match across the
// sections. The panel floats above the composer, so the shells attach it
// themselves; the pieces here are the shared grouping, scoring, and rows.

// The slash panel's measured metrics: the reference's h-8 rows and section
// headers, its 12px row inset and corner, its px-5 status inset, and the
// footer hint's px-4 py-3.
const (
	// SlashRowHeight is one option row's height (the reference's h-8).
	SlashRowHeight float32 = 32
	// SlashSectionHeight is one section header's height (the reference's h-8).
	SlashSectionHeight float32 = 32
	// SlashTitlePercent caps the row title at 40% of the row, the
	// reference's max-w-[40%], so a long name cannot crowd its description.
	SlashTitlePercent float32 = 40
	// SlashStatusRowHeight is one loading or empty row's height: the
	// reference's py-2 over a 13px line.
	SlashStatusRowHeight float32 = 36
	// SlashHintRowHeight is the footer hint row's height: the reference's
	// py-3 over a 13px line.
	SlashHintRowHeight float32 = 44
	// SlashListInset is the scroll list's own inset (the reference's px-1):
	// the rows' 12px rides on it, 16 from the panel's edge in total.
	SlashListInset float32 = 4
	// SlashSectionTracking is the header's tracking-wide at 13px.
	SlashSectionTracking float32 = 0.325
)

// SlashKind names what a slash panel row offers.
type SlashKind uint8

// The panel's section kinds, in the reference's display order.
const (
	SlashKindCommand SlashKind = iota
	SlashKindSkill
	SlashKindAgent
)

// SlashEntry is one row of the slash panel. The shells build them from
// their own catalogs; the IDs are what the choice leaves in the draft —
// `/<ID> ` for a command, `$<ID> ` for a skill, an applied profile for an
// agent.
type SlashEntry struct {
	Kind SlashKind
	ID   string
	// Title is the row's first line: the command or skill ID, or the agent
	// profile's name.
	Title string
	// Detail is the row's second line, localized by the shell.
	Detail string
	// Run, when non-nil, marks a client-local action row: choosing it
	// runs Run immediately instead of inserting a `/<ID> ` token.
	Run func()
	// Score is the match the typed filter earned, from SlashMatch.
	Score int
}

// BuiltinSlashCommandDetail localizes the detail line of a server built-in
// command by ID, falling back to the server's description for everything
// else.
func BuiltinSlashCommandDetail(id, fallback string) string {
	if id == "init" {
		return clienttext.MsgNow("composer.slash.command.init.description", nil)
	}
	return fallback
}

// SlashMatch scores one candidate against the typed filter, or -1 when it
// does not match: an ID prefix outranks an ID substring, then the title,
// then the description.
func SlashMatch(prefix, id, title, description string) int {
	if prefix == "" {
		return 0
	}
	id, title, description = strings.ToLower(id), strings.ToLower(title), strings.ToLower(description)
	switch {
	case strings.HasPrefix(id, prefix):
		return 4
	case strings.Contains(id, prefix):
		return 3
	case strings.Contains(title, prefix):
		return 2
	case strings.Contains(description, prefix):
		return 1
	}
	return -1
}

// SlashEntries groups the panel's rows: the sections keep the reference's
// order — commands, skills, agents — and a section lists its best matches
// first.
func SlashEntries(entries []SlashEntry) []SlashEntry {
	var out []SlashEntry
	for kind := SlashKindCommand; kind <= SlashKindAgent; kind++ {
		out = appendSlashKind(out, entries, kind)
	}
	return out
}

// appendSlashKind appends one kind's matching entries, best match first.
func appendSlashKind(out []SlashEntry, entries []SlashEntry, kind SlashKind) []SlashEntry {
	var group []SlashEntry
	for _, entry := range entries {
		if entry.Kind == kind && entry.Score >= 0 {
			group = append(group, entry)
		}
	}
	sort.SliceStable(group, func(i, j int) bool { return group[i].Score > group[j].Score })
	return append(out, group...)
}

// SlashBestIndex returns the panel's default highlighted row: the best
// match across the sections, as the reference's selection picks.
func SlashBestIndex(entries []SlashEntry) int {
	best, index := -1, 0
	for i, entry := range entries {
		if entry.Score > best {
			best, index = entry.Score, i
		}
	}
	return index
}

// SlashSection is one panel section's build: its localized title, its rows,
// and the loading and empty lines the rows stand in for.
type SlashSection struct {
	Kind    SlashKind
	Title   string
	Entries []SlashEntry
	// Loading shows the section's loading row while its catalog fetches.
	Loading bool
	// LoadingText and EmptyText are the section's status lines, localized
	// by the caller: an empty catalog says so, a filtered-out one says no
	// match.
	LoadingText string
	EmptyText   string
}

// SlashPanelBody builds the panel's scrolling list: a section header when
// more than one section shows, then each section's rows or its status
// line. selected is the flat row index across the sections' entries;
// choosing a row reports the entry. maxHeight caps the list, the
// reference's max-h-56; reveal scrolls the highlighted row into view once,
// as the reference's selection does when the keys or a new query move it.
func SlashPanelBody(c *ui.Context, sections []SlashSection, selected int, maxHeight float32, reveal bool, onChoose func(entry SlashEntry)) {
	t := c.Theme()
	menuTheme := ComposerMenuTheme(t)
	headed := len(sections) > 1
	// The extra Column keeps the Scroll off the panel's direct child list:
	// MyGo's exit copy panics on a direct-child Scroll of an exiting element.
	ui.Column(c).Children(func() {
		list := ui.Scroll(c).Key("slash-list").MaxHeight(maxHeight).Padding(SlashListInset)
		list.Children(func() {
			flat := 0
			for _, section := range sections {
				if headed && section.Title != "" {
					ui.Row(c.Key("slash-section-"+slashKindKey(section.Kind))).Padding(Space0, Space12).
						AlignItems(ui.Center).MinHeight(SlashSectionHeight).Children(func() {
						ui.Text(c, strings.ToUpper(section.Title)).FontSize(13).FontWeight(600).
							LetterSpacing(SlashSectionTracking).SingleLine().TextColor(t.TextMuted)
					})
				}
				switch {
				case section.Loading && len(section.Entries) == 0:
					slashStatusRow(c, "loading", section.Kind, section.LoadingText)
				case len(section.Entries) == 0:
					slashStatusRow(c, "empty", section.Kind, section.EmptyText)
				default:
					for _, entry := range section.Entries {
						entry := entry
						chosen := flat == selected
						row := ui.ButtonBase(c.Key("slash-row-"+slashRowKey(entry))).Padding(Space0, Space12).
							Gap(Space12).AlignItems(ui.Center).MinHeight(SlashRowHeight).Radius(12).
							Justify(ui.Start)
						// The accessible name is the row's token: a screen reader
						// and the tests target the command or skill it fills the
						// draft with, not its description.
						row.Label(entry.Title)
						switch {
						case chosen:
							row.Background(menuTheme.Accent)
						case row.Pressed(), row.Hovered():
							row.Background(menuTheme.AccentHover)
						}
						row.Children(func() {
							text := menuTheme.Text
							if chosen {
								text = menuTheme.AccentText
							}
							ui.Text(c, entry.Title).FontSize(13).FontWeight(500).TextColor(text).
								SingleLine().MaxWidthPercent(SlashTitlePercent)
							if entry.Detail != "" {
								ui.Text(c, entry.Detail).FontSize(13).TextColor(t.TextMuted).
									SingleLine().Grow(1)
							}
						})
						if row.Clicked() {
							onChoose(entry)
						}
						if chosen && reveal {
							row.ScrollIntoView()
						}
						flat++
					}
				}
			}
		})
	})
}

// slashStatusRow is one section's loading or empty line.
func slashStatusRow(c *ui.Context, state string, kind SlashKind, text string) {
	t := c.Theme()
	row := ui.Row(c.Key("slash-"+state+"-"+slashKindKey(kind))).Padding(Space0, Space20).
		AlignItems(ui.Center).MinHeight(SlashStatusRowHeight).Radius(12)
	row.Children(func() {
		ui.Text(c, text).FontSize(13).SingleLine().TextColor(t.TextMuted)
	})
}

// SlashHintRow is the panel's footer: the search hint, shown only while the
// panel has no query to filter with. The row names itself, so geometry and
// the access tree see the row's box, not its text's.
func SlashHintRow(c *ui.Context, text string) {
	t := c.Theme()
	row := ui.Row(c.Key("slash-hint")).Padding(Space0, Space16).Gap(Space8).
		AlignItems(ui.Center).MinHeight(SlashHintRowHeight).Label(text)
	row.Children(func() {
		ui.Icon(c, icons.Info).FontSize(16).TextColor(t.Text)
		ui.Text(c, text).FontSize(13).SingleLine().TextColor(t.TextMuted)
	})
}

// slashRowKey is a row's stable build key.
func slashRowKey(entry SlashEntry) string {
	return slashKindKey(entry.Kind) + "-" + entry.ID
}

// slashKindKey names a kind in a build key.
func slashKindKey(kind SlashKind) string {
	switch kind {
	case SlashKindCommand:
		return "command"
	case SlashKindSkill:
		return "skill"
	default:
		return "agent"
	}
}
