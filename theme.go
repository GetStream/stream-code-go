package main

import (
	"os"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// lightPalette maps each dark-theme hex color used in the TUI to a high-contrast
// equivalent for light terminal backgrounds (macOS Terminal Light, etc.).
var lightPalette = map[string]string{
	// Neutrals (bright-on-dark -> dark-on-light)
	"#FFFFFF": "#020617",
	"#F8FAFC": "#0F172A",
	"#E2E8F0": "#1E293B",
	"#CBD5E1": "#334155",
	"#94A3B8": "#475569",
	"#64748B": "#64748B",
	"#475569": "#94A3B8",
	"#334155": "#CBD5E1",
	"#1E293B": "#E2E8F0",
	"#0F172A": "#F8FAFC",

	// Brand & blues
	"#1769FF": "#1769FF",
	"#38BDF8": "#0284C7",
	"#7DD3FC": "#0369A1",
	"#93C5FD": "#1D4ED8",
	"#60A5FA": "#2563EB",
	"#22D3EE": "#0891B2",

	// Warm accents (Claude, skills, approvals, warnings)
	"#E07A5F": "#C2410C",
	"#F4A261": "#B45309",
	"#F59E0B": "#B45309",
	"#FBBF24": "#B45309",
	"#FACC15": "#A16207",

	// Purple, greens, reds
	"#C084FC": "#7E22CE",
	"#10B981": "#047857",
	"#34D399": "#059669",
	"#22C55E": "#15803D",
	"#4ADE80": "#15803D",
	"#86EFAC": "#15803D",
	"#EF4444": "#DC2626",
	"#F87171": "#DC2626",
}

// tc returns a Lipgloss AdaptiveColor for darkHex so every element stays readable
// on both dark and light terminal themes without changing dark-theme appearance.
func tc(darkHex string) lipgloss.AdaptiveColor {
	key := strings.ToUpper(strings.TrimSpace(darkHex))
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
