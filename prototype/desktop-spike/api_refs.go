package main

import (
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// Compile-time P1 checks: the amended desktop spec cites these MyGo
// v0.11.1 symbols. They are referenced here so a version bump that drops
// them fails the spike build even before the panels use them.
var (
	_ = editor.View
	_ = editor.DiffView
	_ = ui.Icon
	_ = ui.DialogBase
	_ = ui.Modal
)
