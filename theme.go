package main

import (
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// nativeTextColors lists neutral foreground tokens that intentionally resolve
// to lipgloss.NoColor{} (the terminal's own default foreground). This keeps
// primary headings, prompts, model names, and prose matched to the active
// terminal theme, even in multiplexers (tmux) or terminals with stale OSC 11
// or COLORFGBG reports where light/dark detection disagrees with the background.
var nativeTextColors = map[string]struct{}{
	"#FFFFFF": {},
	"#F8FAFC": {},
	"#E2E8F0": {},
	"#CBD5E1": {},
	"#0F172A": {},
}

// lightPalette maps each non-native accent or muted hex color to a light-mode
// counterpart that maintains clear contrast on light backgrounds (#FFFFFF) AND
// remains legible on dark backgrounds (#1E1E1E) if a terminal misreports its theme.
var lightPalette = map[string]string{
	// Muted text, dividers, tracks (legible on both light and dark backgrounds)
	"#94A3B8": "#64748B",
	"#64748B": "#64748B",
	"#475569": "#94A3B8",
	"#334155": "#CBD5E1",
	"#1E293B": "#94A3B8",

	// Brand & blues
	"#1769FF": "#1769FF",
	"#38BDF8": "#0284C7",
	"#7DD3FC": "#0284C7",
	"#93C5FD": "#2563EB",
	"#60A5FA": "#2563EB",
	"#22D3EE": "#0891B2",

	// Warm accents (Claude, skills, approvals, warnings)
	"#E07A5F": "#D95D39",
	"#F4A261": "#D97706",
	"#F59E0B": "#D97706",
	"#FBBF24": "#D97706",
	"#FACC15": "#CA8A04",

	// Purple, greens, reds
	"#C084FC": "#9333EA",
	"#10B981": "#059669",
	"#34D399": "#059669",
	"#22C55E": "#16A34A",
	"#4ADE80": "#16A34A",
	"#86EFAC": "#16A34A",
	"#EF4444": "#DC2626",
	"#F87171": "#DC2626",
}

// tc returns a terminal-safe color for darkHex: primary text uses the terminal's
// native default foreground (NoColor), while accents and dividers adapt cleanly
// between light and dark themes.
func tc(darkHex string) lipgloss.TerminalColor {
	key := strings.ToUpper(strings.TrimSpace(darkHex))
	if _, native := nativeTextColors[key]; native {
		return lipgloss.NoColor{}
	}
	if lightHex, ok := lightPalette[key]; ok {
		return lipgloss.AdaptiveColor{Light: lightHex, Dark: key}
	}
	return lipgloss.AdaptiveColor{Light: key, Dark: key}
}

// initTheme configures Lipgloss's light/dark palette BEFORE Bubble Tea enters raw mode,
// preventing OSC 11 background-color queries from racing Bubble Tea's stdin reader.
func initTheme(mode string) {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" || m == "auto" {
		if env := strings.ToLower(strings.TrimSpace(os.Getenv("STREAM_CODE_THEME"))); env == "light" || env == "dark" {
			m = env
		}
	}
	switch m {
	case "light":
		lipgloss.SetHasDarkBackground(false)
	case "dark":
		lipgloss.SetHasDarkBackground(true)
	default:
		// Trigger OSC 11 / COLORFGBG detection now while stdin is still owned by main.
		_ = lipgloss.HasDarkBackground()
	}
}
