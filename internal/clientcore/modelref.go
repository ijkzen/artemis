package clientcore

import "strings"

// SplitModelReference splits the durable `provider/model#variant` selection
// into its base `provider/model` and its variant. The variant is empty for a
// selection without an overlay, including an explicit `default` variant,
// which the catalog treats as no overlay.
func SplitModelReference(reference string) (base, variant string) {
	if index := strings.Index(reference, "#"); index >= 0 {
		base, variant = reference[:index], reference[index+1:]
	} else {
		base = reference
	}
	if variant == "default" {
		variant = ""
	}
	return base, variant
}

// JoinModelReference returns the selection of variant over base. An empty or
// default variant selects the base model alone.
func JoinModelReference(base, variant string) string {
	if variant == "" || variant == "default" {
		return base
	}
	return base + "#" + variant
}
