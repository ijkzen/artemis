package clientui

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// The layout scale and the measured settings metrics. A page composes these
// names instead of writing numbers, so its spacing cannot drift from
// DESIGN.md §4.1 or from the reference the metrics were measured on.

// Spacing is the only allowed spacing scale: base 4, rhythm 8, per DESIGN.md
// SPC-01. Space6 and Space10 are the reference's own half steps — its
// gap-1.5, py-1.5 and pr-2.5 — measured on surfaces this client replicates
// 1:1, so they join the scale instead of bending a replicated value.
const (
	Space0  float32 = 0
	Space2  float32 = 2
	Space4  float32 = 4
	Space6  float32 = 6
	Space8  float32 = 8
	Space10 float32 = 10
	Space12 float32 = 12
	Space16 float32 = 16
	Space20 float32 = 20
	Space24 float32 = 24
	Space32 float32 = 32
	Space40 float32 = 40
	Space48 float32 = 48
	Space56 float32 = 56
	Space64 float32 = 64
)

// Settings layout metrics. The page margins and field rhythm come from
// DESIGN.md §4.1; the provider split metrics are measured from ZCode's
// settings frame and ModelProviderSection: navigation column 224 DIP wide,
// navigation inset 8 with 12-DIP groups and 8-DIP rows, detail inset 24 on
// every edge.
const (
	// SettingsNavWidth is the settings category column (ZCode's 268px
	// sidebar, SettingsPage.tsx:1548).
	SettingsNavWidth float32 = 268

	// ProviderNavWidth is the provider list column inside the split.
	ProviderNavWidth float32 = 224
	// ProviderNavInset is the padding around the provider list.
	ProviderNavInset float32 = Space8
	// ProviderNavGroupGap separates the search from the list and one
	// provider group from the next.
	ProviderNavGroupGap float32 = Space12
	// ProviderNavRowGap separates adjacent provider rows (A11Y-03: 8).
	ProviderNavRowGap float32 = Space8
	// ProviderDetailInset is the padding inside the provider detail.
	ProviderDetailInset float32 = Space24

	// ControlHeight is the standard desktop control height.
	ControlHeight float32 = 32
	// IconControlSize is the desktop icon-button target (A11Y-03: 28).
	IconControlSize float32 = 28

	// SearchFieldHeight is the search field's measured height, 36 DIP: the
	// ZCode reference's SettingsSearchInput (size="lg"). One step above
	// ControlHeight, so a column's filter reads as one box rather than as
	// another list row.
	SearchFieldHeight float32 = 36
	// SearchFieldInset is the search field's horizontal padding, 12 DIP,
	// which puts the magnifier 12 in from the box's leading edge as the
	// reference does.
	SearchFieldInset float32 = Space12
	// SearchFieldGap separates the magnifier from the text inside the
	// search field, 8 DIP, so the text follows the glyph and never starts
	// at the box's edge.
	SearchFieldGap float32 = Space8
	// Hairline is the width of a one-DIP divider.
	Hairline float32 = 1
	// ScrollbarGutter reserves the scroll bar's strip inside a scroll pane,
	// like CSS scrollbar-gutter: stable, so a scrolling list or form never
	// paints its controls under the bar.
	ScrollbarGutter float32 = Space8
	// ProviderModelEmptyHeight is the provider model list's empty
	// placeholder, 48 DIP as the reference's dashed h-12 box.
	ProviderModelEmptyHeight float32 = 48
	// ProviderFeedbackHeight is the minimum height of the provider detail's
	// floating save feedback, 44 DIP as the reference's min-h-11 bar.
	ProviderFeedbackHeight float32 = 44
)

// Transcript metrics, measured from ZCode's conversation timeline and row
// components: the reading column is the reference's max-w-6xl (1152), turns
// sit 20 apart, the user bubble caps at max-w-xl (576) with a 12-DIP radius
// and a 2-DIP top-right corner, and the work history folds under a header
// whose panel body keeps 16-DIP rows.
const (
	// TranscriptMaxWidth is the conversation column's cap (ZCode max-w-6xl).
	TranscriptMaxWidth float32 = 1152
	// TranscriptInset is the outer horizontal gutter around the reading
	// column below the wide breakpoint (ZCode --conversation-inset: 16px).
	TranscriptInset float32 = Space16
	// TranscriptWideInset is the reserved wide-breakpoint inset token.
	TranscriptWideInset float32 = Space24
	// TranscriptWideMin is the width from which the wide inset and the query
	// rail apply (ZCode names the rail breakpoint at 800).
	TranscriptWideMin float32 = 800
	// TranscriptTurnGap separates a turn's flow items (ZCode gap-5).
	TranscriptTurnGap float32 = Space20
	// TranscriptTurnTopGap is a turn's breathing room above its prompt
	// (ZCode pt-14), and TranscriptTurnBottomGap the room below the turn
	// (ZCode pb-5).
	TranscriptTurnTopGap    float32 = Space56
	TranscriptTurnBottomGap float32 = Space20
	// TranscriptBottomGap is the list's bottom padding (ZCode pb-5).
	TranscriptBottomGap float32 = Space20
	// TranscriptWorkGap separates folded work items: ZCode's gap-1 (4) plus
	// its 12-DIP inter-item padding, which a gap-1-only reading missed.
	TranscriptWorkGap float32 = Space16
	// TranscriptRailLeft is the query map's left inset over the transcript's
	// root (ZCode left-3), and TranscriptRailWidth the rail's own column
	// (ZCode w-6). The reference floats the rail over the timeline's left
	// edge instead of reserving a column for it, so the reading column keeps
	// the reference's own inset.
	TranscriptRailLeft  float32 = Space12
	TranscriptRailWidth float32 = Space24
	// TranscriptRailMargin is the room the query map keeps at the
	// transcript root's top and bottom (ZCode max-h calc(100%-6rem), 48 each
	// way), TranscriptRailPadding the rail's own py-1, and
	// TranscriptRailPitch one mark's row slot (ZCode h-2.5, also the rail's
	// virtual estimateSize 10).
	TranscriptRailMargin  float32 = Space48
	TranscriptRailPadding float32 = Space4
	TranscriptRailPitch   float32 = 10
	// TranscriptRailBarHeight is the mark itself (ZCode h-0.5), and the
	// bar widths are the hover mountain: the idle line (ZCode w-2) grows
	// from its left edge to the mid, near and peak widths — the reference's
	// scaleX 1.25, 1.7 and 2.6 times the view's 1.5, clamped to 3, on the
	// 8px idle base (resolveConversationTurnNavigatorBarVisualState and the
	// ×1.5 in ConversationTurnNavigatorItemView).
	TranscriptRailBarHeight float32 = 2
	TranscriptRailBarIdle   float32 = 8
	TranscriptRailBarMid    float32 = 15
	TranscriptRailBarNear   float32 = 20.4
	TranscriptRailBarPeak   float32 = 24
	// TranscriptRailOpacityIdle, Mid, Near and Active are the mark
	// opacities by the same states: the idle 0.58, the mid neighbor 0.72 —
	// also the floor a running turn's newest mark keeps (max(opacity, 0.72))
	// — the near one 0.86, and the scroll-tracked active bar 0.9, which
	// shows in the foreground color rather than the subtlest one.
	TranscriptRailOpacityIdle   float32 = 0.58
	TranscriptRailOpacityMid    float32 = 0.72
	TranscriptRailOpacityNear   float32 = 0.86
	TranscriptRailOpacityActive float32 = 0.9
	// TranscriptRailInset is the outer horizontal gutter around the reading column while
	// the query map shows: the reference widens --conversation-inset from
	// 16 to 48 (ConversationTimeline's min-[800px] rule) so the rail's hit
	// zone at 12..36 never covers the text, and the composer shares it.
	TranscriptRailInset float32 = Space48
	// TranscriptRailBarDuration is the hover mountain's transition (ZCode
	// duration-150 ease-out), TranscriptRailEnterDuration one mark's
	// entrance (zcode-turn-navigator-enter, 180ms ease-out), and
	// TranscriptRailShellDuration the rail's own entrance (the nav's
	// transition, 150ms ease-out).
	TranscriptRailBarDuration   = 150 * time.Millisecond
	TranscriptRailEnterDuration = 180 * time.Millisecond
	TranscriptRailShellDuration = 150 * time.Millisecond
	// TranscriptHoverCard measures the mark's hover preview card (ZCode
	// HoverCardContent over the shadcn base): w-80 at p-3 with space-y-2,
	// the base's rounded-lg, 8 right of the mark (side right, sideOffset 8).
	TranscriptHoverCardWidth   float32 = 320
	TranscriptHoverCardPadding float32 = Space12
	TranscriptHoverCardGap     float32 = Space8
	TranscriptHoverCardRadius  float32 = 8
	TranscriptHoverCardOffset  float32 = Space8
	// TranscriptPreviewChars caps a hover preview at 220 characters over at
	// most 2 paragraphs, ending a longer one with "..." (the reference's
	// buildPreviewText defaults).
	TranscriptPreviewChars      = 220
	TranscriptPreviewParagraphs = 2

	// UserBubbleMaxWidth is the prompt bubble's cap (ZCode max-w-xl).
	UserBubbleMaxWidth float32 = 576
	// UserBubbleRadius is the bubble's corner; the top-right one is the
	// reference's rounded-tr-xs, 2.
	UserBubbleRadius   float32 = 12
	UserBubbleCorner   float32 = 2
	UserBubbleInsetY   float32 = Space12
	UserBubbleInsetX   float32 = Space16
	UserBubbleGap      float32 = Space8
	UserBubbleCollapse float32 = 120

	// ReasoningIndent is the left rail's offset and rule inset (ZCode ml-2
	// + border-l + pl-3.5).
	ReasoningIndent float32 = Space8
	ReasoningRule   float32 = 14
	// ReasoningMaxHeight bounds the unfolded thought (ZCode max-h-60).
	ReasoningMaxHeight float32 = 240
	// ReasoningPreviewFade is the streaming summary line's edge fade (ZCode's
	// 16px mask over a rolled line).
	ReasoningPreviewFade float32 = 16
	// ToolDetailMaxHeight bounds a tool result's scroll box (DESIGN TR-03:
	// 320).
	ToolDetailMaxHeight float32 = 320
	// ToolGroupMaxHeight bounds a folded work group's body.
	ToolGroupMaxHeight float32 = 480
	// ToolDetailRadius is the expanded detail card's corner (rounded-xl).
	ToolDetailRadius float32 = 12

	// ScrollbarLane is the gutter a scroll container's content keeps clear
	// on its right for MyGo's overlay scrollbar: the track is 12 wide
	// (6-DIP thumb with 3 on each side), and the bar shows whenever the
	// pointer rests over the scroll, so content laid to the box edge sits
	// under the thumb.
	ScrollbarLane float32 = Space12
)

// Side pane metrics, measured from ZCode's AnimatedSidePanePanel,
// SidePaneTabTrigger, SidePaneTabOverview, NewTabLauncher, and
// GitPaneChangeCard. The strip is a 48-DIP band (p-0, a 1-DIP bottom line)
// whose tabs stand 28 tall, 156 wide with a 60-DIP floor, 4 apart, and 14
// text; the left overview slot is 40 wide and the trailing action group
// carries pl-1 pr-2. The pane opens at 45% of the body with a 240-DIP floor
// against a 360-DIP content column.
const (
	// PaneTabStripHeight is the tab strip's band (ZCode h-12).
	PaneTabStripHeight float32 = Space48
	// PaneOverviewSlotWidth is the left overview slot (pl-2 8 + icon-md 28 +
	// pr-1 4 = 40, AnimatedSidePanePanel.tsx:1059).
	PaneOverviewSlotWidth   float32 = 40
	PaneOverviewInsetLeft   float32 = Space8
	PaneOverviewInsetRight  float32 = Space4
	PaneStripRightInsetLeft float32 = Space4
	// PaneStripRightInsetRight is the trailing action group's pr-2 (8,
	// AnimatedSidePanePanel.tsx:1153).
	PaneStripRightInsetRight float32 = Space8
	// PaneTabHeight is one tab (ZCode !h-7).
	PaneTabHeight float32 = 28
	// PaneTabGap separates tabs and icon from title (ZCode gap-1).
	PaneTabGap float32 = Space4
	// PaneTabInsetX / PaneTabInsetRight are one tab's px-1.5 pr-2 (6 / 8),
	// measured inside a 1-DIP transparent border (SidePaneTabTrigger.tsx:154).
	PaneTabInsetX     float32 = Space6
	PaneTabInsetRight float32 = Space8
	// PaneTabBasisWidth is one tab's default and cap (ZCode
	// flex-[1_1_9.75rem] max-w-39).
	PaneTabBasisWidth float32 = 156
	// PaneTabMinWidth is a tab's floor once the strip fills (ZCode min-w-15).
	PaneTabMinWidth float32 = 60
	// PaneTabOverflowTolerance is resolveSidePaneTabsOverflow's tolerance
	// (sidePaneLayout.ts:6,27).
	PaneTabOverflowTolerance float32 = 1
	// PaneTabFontSize is a tab's title and overview row text size (ZCode
	// text-ui-base = --ui-font-size 14px, styles.css:94,269).
	PaneTabFontSize float32 = 14
	// PaneIconSize is a tab's type icon (ZCode size-4), and PaneCloseSize
	// the close button's hit box: the reference's icon-xs, a 20-DIP box
	// around a 12 glyph, absolute at right-1 with rounded-md (6).
	PaneIconSize        float32 = Space16
	PaneCloseSize       float32 = 20
	PaneCloseRadius     float32 = Space6
	PaneCloseInsetRight float32 = Space4
	// PaneTabCloseReserve keeps unhovered overflow text clear of the
	// absolute close button: the reference's fade mask reaches transparent
	// 20px (1.25rem) before the content span's right edge
	// (SidePaneTabTrigger.tsx:251-252).
	PaneTabCloseReserve float32 = 20
	// PaneActionSize is the strip's overview, "+" and toggle targets
	// (ZCode icon-md = size-7 = 28). PaneTouchTarget is the touch minimum
	// hit box for those actions and tab rows (44, the mobile audit floor).
	PaneActionSize float32 = IconControlSize
	// PaneTouchTarget is the minimum touch hit side used by the strip's
	// DensityComfortable adaptation (mobile audit MinHitSide = 44).
	PaneTouchTarget float32 = 44
	// paneTouchCloseHitWidth is the width of the nested close hit box on
	// touch: 28 wide keeps it clear of narrow tabs' center and icon while
	// staying 44 tall. Nested close is pruned from a11y (outer select
	// button carries the 44 floor), so audit checks the outer button only.
	paneTouchCloseHitWidth float32 = 28
	// paneTouchCloseIconRightPad is the inner right padding on the 28-wide
	// close hit box that places the 20 box center at tab right - 15:
	// hit right (= tab right) - 5 pad - 10 half box = tab right - 15.
	paneTouchCloseIconRightPad float32 = 5

	// Overview popover metrics (SidePaneTabOverview.tsx:155-260, command.tsx,
	// input-group.tsx, popover.tsx).
	PaneOverviewPanelWidth       float32 = 288 // w-72
	PaneOverviewRadius           float32 = Space12
	PaneOverviewSideOffset       float32 = Space4 // PopoverContent sideOffset
	PaneOverviewListMaxHeight    float32 = 320    // max-h-80
	PaneOverviewSearchHeight     float32 = 41     // p-1*2 (8) + h-8 (32) + 1 border
	PaneOverviewSearchIconSlot   float32 = 24     // pl-2 (8) + size-4 (16)
	PaneOverviewInputInsetLeft   float32 = Space6 // pl-1.5
	PaneOverviewInputInsetRight  float32 = Space12
	PaneOverviewGroupInset       float32 = Space4 // p-1
	PaneOverviewHeadingInsetY    float32 = Space8 // px-2 py-2
	PaneOverviewHeadingInsetX    float32 = Space8
	PaneOverviewRowHeight        float32 = 32 // min-h-8
	PaneOverviewRowInsetY        float32 = Space6
	PaneOverviewRowInsetX        float32 = Space8
	PaneOverviewItemGap          float32 = Space8 // gap-2
	PaneOverviewItemMarginBottom float32 = Space2 // mb-0.5
	PaneOverviewItemIconSlot     float32 = 20     // size-5
	PaneOverviewTimeInsetRight   float32 = Space2 // mr-0.5
	PaneOverviewEmptyInsetY      float32 = Space20
	PaneOverviewEmptyInsetX      float32 = Space16

	// PaneDefaultPercent is the pane's share of the body when it opens
	// (ZCode SIDE_PANE_DEFAULT_EXPANDED_SIZE).
	PaneDefaultPercent float32 = 45
	// PaneMinWidth is the pane's floor (ZCode minSize) and
	// PaneContentMinWidth the content column's (ZCode conversation-column
	// minSize).
	PaneMinWidth        float32 = 240
	PaneContentMinWidth float32 = 360
	// PaneLauncherInsetX/Y is the launcher's padding (ZCode px-7 py-6) and
	// PaneLauncherGap the room between its sections (gap-6).
	PaneLauncherInsetX float32 = 28
	PaneLauncherInsetY float32 = Space24
	PaneLauncherGap    float32 = Space24
	// PaneToolMaxWidth caps the launcher grid (ZCode max-w-3xl) and
	// PaneToolColumnsMin the width from which it runs two columns (ZCode's
	// 36rem container width).
	PaneToolMaxWidth   float32 = 768
	PaneToolColumnsMin float32 = 576
	// PaneToolIconSize is a tool row's icon block (ZCode size-12
	// rounded-xl), PaneToolRowInsetY its vertical padding (py-2.5), and
	// PaneToolRowGap the gap between icon and label (gap-3).
	PaneToolIconSize  float32 = 48
	PaneToolRowInsetY float32 = 10
	PaneToolRowGap    float32 = Space12
	// ReviewRowHeight is one changed-file row (ZCode GitPaneChangeCard
	// h-8) and ReviewRowInset its horizontal padding (px-3).
	ReviewRowHeight float32 = 32
	ReviewRowInset  float32 = Space12
	// ReviewLineCap is the inline diff's rendered line cap; the wire clips
	// the text at 64 KiB, and the view renders the first 300 lines over a
	// note so one build cannot lay out thousands of rows.
	ReviewLineCap = 300
)

// Files panel metrics, measured from ZCode's FileManagerPane,
// WorkspaceFileTree and PreviewPane. The panel is a 40-DIP header bar
// over a split: the directory pane defaults to 192 DIP (160 minimum, 60%
// maximum) and collapses to a single pane below 384 DIP. Tree rows are 28
// DIP high with 12-DIP indentation, a 16-DIP icon column, and 8/8 padding.
const (
	// FilesHeaderHeight is the file-manager toolbar (ZCode h-10).
	FilesHeaderHeight float32 = Space40
	// FilesNavInsetX is the space either side of the nav toggle (px-1.5),
	// and FilesNavDividerHeight the short rule after it (h-[12px]).
	FilesNavInsetX        float32 = Space6
	FilesNavDividerHeight float32 = Space12
	// FilesNavToggleSize is the header toggle's icon-md target (28 DIP).
	FilesNavToggleSize float32 = 28
	FilesHeaderInsetX  float32 = Space12
	// FilesHeaderActionInset is the trailing action group's pr-1.5 (6).
	FilesHeaderActionInset float32 = Space6
	FilesHeaderGap         float32 = Space8
	FilesBreadcrumbGap     float32 = Space2
	// FilesTreeDefaultWidth is the directory pane's width (defaultSize
	// 192px), FilesTreeMinWidth its floor (minSize 160px), and
	// FilesTreeMaxPercent its share cap when wide (maxSize 60%).
	FilesTreeDefaultWidth float32 = 192
	FilesTreeMinWidth     float32 = 160
	FilesTreeMaxPercent   float32 = 60
	// FilesNarrowWidth is the reference's compact breakpoint (384px).
	FilesNarrowWidth float32 = 384

	// FilesTreeListInsetX is the scroll area's horizontal padding (px-2),
	// FilesTreeRowInsetX the row wrapper's (px-1), and the row itself sits
	// at depth*12 + 8 with 8 right padding (pl-[calc(depth*0.75rem+0.5rem)]
	// pr-2).
	FilesTreeListInsetX      float32 = Space8
	FilesTreeRowInsetX       float32 = Space4
	FilesTreeRowHeight       float32 = 28
	FilesTreeRowRadius       float32 = Space8
	FilesTreeRowGap          float32 = Space6
	FilesTreeIndent          float32 = Space12
	FilesTreeRowPaddingLeft  float32 = Space8
	FilesTreeRowPaddingRight float32 = Space8
	FilesTreeIconBox         float32 = Space16
	FilesTreeChevronSize     float32 = Space12
	FilesTreeFileIconSize    float32 = Space16
	FilesTreeStatusSize      float32 = Space12
	FilesTreeStatusMargin    float32 = Space8
	// FilesGuideOffset is where the first hierarchy rule lands inside a row
	// (border 1 + left-2.5 10 + 1px rule at 5 in its 12-DIP cell), with
	// FilesGuidePitch the 12-DIP step between levels.
	FilesGuideOffset float32 = 16
	FilesGuidePitch  float32 = Space12

	// FilesSearchHeight is the search input (h-7), FilesSearchInsetLeft
	// its text inset before the icon (pl-7 = 28), FilesSearchInsetRight the
	// trailing inset (pr-7), FilesSearchIconSize the 14-DIP magnifier,
	// FilesSearchClearSize the icon-xs 20-DIP clear target, and
	// FilesSearchClearRight its 4-DIP right inset (right-1).
	// FilesSearchInsetTop is the h-2 spacer above the search row (the
	// reference's standalone spacer div, or the pt-3 of the mobile overlay's
	// back button), keeping the input off the header's hairline. Together
	// with the row's pb-2 it gives the box 8 DIP on both sides.
	FilesSearchInsetTop   float32 = Space8
	FilesSearchHeight     float32 = 28
	FilesSearchRadius     float32 = Space6
	FilesSearchInsetLeft  float32 = 28
	FilesSearchInsetRight float32 = 28
	FilesSearchIconSize   float32 = 14
	FilesSearchClearSize  float32 = Space20
	FilesSearchClearRight float32 = Space4

	// FilesToolbarTitleInset is the workspace heading's pl-2.5 pr-0.5 py-1,
	// FilesActionSize the icon-sm 24-DIP toolbar target and
	// FilesActionIconSize its 14-DIP glyph.
	FilesToolbarTitleInsetLeft  float32 = 10
	FilesToolbarTitleInsetRight float32 = Space2
	FilesToolbarTitleInsetY     float32 = Space4
	FilesActionSize             float32 = 24
	FilesActionIconSize         float32 = 14
	FilesActionRadius           float32 = Space6

	// FilesNoticeMinHeight is the empty/loading/error notice's min-h-32,
	// FilesNoticeGap its gap-2, FilesNoticeInsetX its px-4 and
	// FilesNoticeIconSize its size-4 glyph.
	FilesNoticeMinHeight float32 = 128
	FilesNoticeGap       float32 = Space8
	FilesNoticeInsetX    float32 = Space16
	FilesNoticeIconSize  float32 = Space16

	// FilesEmptyPreviewIconSize is the picker's size-6 folder,
	// FilesEmptyPreviewGap its gap-3 and FilesEmptyPreviewInset its p-4.
	FilesEmptyPreviewIconSize float32 = Space24
	FilesEmptyPreviewGap      float32 = Space12
	FilesEmptyPreviewInset    float32 = Space16

	// FilesPreviewInset is the loading/error/empty message's p-3. The code
	// viewer is @pierre/diffs defaults trimmed to ZCode's settings: 12-DIP
	// text on a 20-DIP line, gutter content at least 3ch plus 2ch left and
	// 1ch right padding, code lines indented 2ch and 1ch trailing, and an
	// 8-DIP block padding.
	FilesPreviewInset         float32 = Space12
	FilesPreviewFontSize      float32 = 12
	FilesPreviewLineHeight    float32 = 20
	FilesPreviewPaddingBlock  float32 = Space8
	FilesPreviewPaddingInline float32 = Space8
	FilesPreviewPartialRadius float32 = Space8
	FilesPreviewPartialInset  float32 = Space12
	FilesPreviewPartialGap    float32 = Space8
	FilesPreviewPartialMargin float32 = Space12
	FilesPreviewPartialIcon   float32 = Space16
	// FilesPreviewMaxBytes is the reference's 512 KB preview cap.
	FilesPreviewMaxBytes = 512 << 10
)

// Approval card metrics, measured from ZCode's PermissionDialog: the card
// pads 12 with a 12-DIP flow between its blocks, the header-reason-preview
// group breathes 16, option rows sit 4 apart with 12/8 insets and a 20-DIP
// index column, the command preview clips at three lines and scrolls ten,
// and the edit diff scrolls within 240. The card radius keeps DESIGN.md
// SHP-01's cap of 12 where the reference uses 16.
const (
	// ApprovalCardRadius is the dock card's corner (DESIGN cap; reference
	// rounded-2xl).
	ApprovalCardRadius float32 = 12
	// ApprovalCardPadding is the card's padding on every edge (p-3), and
	// ApprovalCardGap the flow between the card's blocks (gap-3).
	ApprovalCardPadding float32 = Space12
	ApprovalCardGap     float32 = Space12
	// ApprovalSectionGap separates title, reason, and preview (space-y-4).
	ApprovalSectionGap float32 = Space16
	// ApprovalRowGap separates option rows and a row's label from its
	// description (space-y-1).
	ApprovalRowGap float32 = Space4
	// ApprovalRowInsetX/Y are one option row's padding (px-3 py-2).
	ApprovalRowInsetX float32 = Space12
	ApprovalRowInsetY float32 = Space8
	// ApprovalRowGapX separates a row's index column from its body
	// (gap-3).
	ApprovalRowGapX float32 = Space12
	// ApprovalIndexWidth is the numbered column (w-5).
	ApprovalIndexWidth float32 = Space20
	// ApprovalTouchRowMinHeight keeps a touch option row at the 44-DIP
	// target (A11Y-03).
	ApprovalTouchRowMinHeight float32 = 44
	// ApprovalCommandClip is the collapsed command preview's line count and
	// ApprovalCommandLines the expanded scroll's (3lh / 10lh).
	ApprovalCommandClip  = 3
	ApprovalCommandLines = 10
	// ApprovalCommandLineHeight is one mono command line's height, and
	// ApprovalCommandMaxHeight the expanded viewport's cap.
	ApprovalCommandLineHeight float32 = 19
	ApprovalCommandMaxHeight  float32 = 190
	// ApprovalDiffMaxHeight bounds the edit diff's scroll box (max-h-60).
	ApprovalDiffMaxHeight float32 = 240
)

// Question card metrics, measured from ZCode's ElicitationDialog: the card
// pads 12 with a 12-DIP flow between its blocks, the header chip is a pill
// with 8/2 insets capped at 160, option rows sit 4 apart with 12/8 insets
// and a 20-DIP index column, the multi-select box is a 16-DIP rounded
// square carrying a 12-DIP check, the page stepper uses 28/44-DIP targets
// with a 40-DIP counter, and the body scrolls within 672 bounded by the
// window's room. The card radius keeps DESIGN.md SHP-01's cap of 12 where
// the reference uses rounded-2xl.
const (
	// QuestionCardRadius is the dock card's corner (DESIGN cap; reference
	// rounded-2xl), shared with the approval card's dock.
	QuestionCardRadius float32 = ApprovalCardRadius
	// QuestionCardPadding is the card's padding on every edge (p-3), and
	// QuestionCardGap the flow between the card's blocks (gap-3).
	QuestionCardPadding float32 = Space12
	QuestionCardGap     float32 = Space12
	// QuestionRowGap separates option rows (space-y-1).
	QuestionRowGap float32 = Space4
	// QuestionRowInsetX/Y are one option row's padding (px-3 py-2), and
	// QuestionRowGapX separates a row's marker from its body (gap-3).
	QuestionRowInsetX float32 = Space12
	QuestionRowInsetY float32 = Space8
	QuestionRowGapX   float32 = Space12
	// QuestionIndexWidth is the numbered column (w-5).
	QuestionIndexWidth float32 = Space20
	// QuestionChipInsetX/Y are the header chip's padding (px-2 py-0.5), and
	// QuestionChipMaxWidth the chip's cap (max-w-40).
	QuestionChipInsetX   float32 = Space8
	QuestionChipInsetY   float32 = Space2
	QuestionChipMaxWidth float32 = 160
	// QuestionCheckboxSize is the multi-select box (size-4),
	// QuestionCheckboxRadius its corner (rounded-sm), and QuestionCheckSize
	// the check inside it (size-3).
	QuestionCheckboxSize   float32 = 16
	QuestionCheckboxRadius float32 = Space4
	QuestionCheckSize      float32 = 12
	// QuestionPageIconSize is one stepper chevron's size (size-3), and
	// QuestionPageCounterWidth the page counter's floor (min-w-10). The
	// stepper's hit target is 28 on desktop and 44 on touch (A11Y-03).
	QuestionPageIconSize     float32 = 12
	QuestionPageCounterWidth float32 = 40
	// QuestionBodyMaxHeight caps the card's scroll at 42rem (further bounded
	// by the window room so the note and footer stay on screen), and
	// QuestionButtonMinHeight the desktop footer actions' height (Button lg);
	// touch footer actions and option rows take 44 DIP.
	QuestionBodyMaxHeight   float32 = 672
	QuestionButtonMinHeight float32 = Space32
)

// SettingsField renders a label above its control, four DIPs apart, as
// SET-02 requires. The label is visible as well as accessible.
func SettingsField(c *ui.Context, label string, build func()) ui.Element {
	field := ui.Column(c).FillWidth().Gap(Space4)
	field.Children(func() {
		ui.Text(c, label).FontSize(12 * textScale(c)).TextColor(c.Theme().TextMuted)
		build()
	})
	return field
}

// SettingsSection renders a section heading followed by the section's
// content, twelve DIPs apart.
func SettingsSection(c *ui.Context, title string, build func()) ui.Element {
	section := ui.Column(c).FillWidth().Gap(Space12)
	section.Children(func() {
		ui.Text(c, title).Bold().Role(ui.RoleHeading).Level(3)
		build()
	})
	return section
}

// SearchFieldOptions names a search field and the text it filters.
type SearchFieldOptions struct {
	// Key identifies the field across frames.
	Key string
	// Query is the text the field edits and the view filters by.
	Query *string
	// Label names the field; the placeholder defaults to it.
	Label string
	// Placeholder shows while the field is empty; empty uses Label.
	Placeholder string
	// Density selects compact desktop (zero value) or touch metrics.
	Density Density
	// ClearLabel names the touch clear icon button; empty uses the catalog's
	// localized session-filter clear label.
	ClearLabel string
}

// SearchField is the shared search field: one bordered box with the
// magnifier inside its leading edge, the text after it, and a clear button
// at its trailing edge while it holds text. The box is the search landmark
// and its input carries the label. Compact density takes the measured
// settings metrics above; DensityComfortable adapts the same anatomy to
// 44-DIP touch targets and 16-DIP input text.
func SearchField(c *ui.Context, o SearchFieldOptions) ui.Element {
	if o.Placeholder == "" {
		o.Placeholder = o.Label
	}
	if o.Density == DensityComfortable {
		return touchSearchField(c, o)
	}
	return ui.SearchField(c.Key(o.Key), o.Query).
		Role(ui.RoleSearch).Label(o.Label).Placeholder(o.Placeholder).
		Padding(Space8, SearchFieldInset).Gap(SearchFieldGap).
		Height(SearchFieldHeight)
}

// SettingsSplitOptions describes a two-column settings split.
type SettingsSplitOptions struct {
	// NavWidth is the navigation column's width.
	NavWidth float32
	// NavInset is the padding inside the navigation column.
	NavInset float32
	// DetailInset is the padding inside the detail column.
	DetailInset float32
	Nav         func()
	Detail      func()
}

// SettingsSplit renders the navigation column, one hairline, and the detail
// column. The detail column owns the measured inset, so every settings page
// gets the same gutter and the page cannot hand-write a one-sided padding.
func SettingsSplit(c *ui.Context, o SettingsSplitOptions) ui.Element {
	split := ui.Row(c).Grow(1).FillWidth()
	split.Children(func() {
		nav := ui.Column(c).Width(o.NavWidth).FillHeight()
		if o.NavInset > 0 {
			nav.Padding(o.NavInset)
		}
		nav.Children(o.Nav)
		ui.Box(c).Width(Hairline).FillHeight().Background(c.Theme().Border)
		detail := ui.Column(c).Grow(1).FillHeight()
		if o.DetailInset > 0 {
			detail.Padding(o.DetailInset)
		}
		detail.Children(o.Detail)
	})
	return split
}
