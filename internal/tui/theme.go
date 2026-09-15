package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Theme uses the terminal's 16-colour palette so pilore follows whatever theme
// the terminal is running (the design mockups' amber maps to ANSI yellow).
type Theme struct {
	Text, Muted, Dim, Accent, User, Warn, Good lipgloss.Style
	Selected, SelectedAccent                   lipgloss.Style
	Match, SelectedMatch                       lipgloss.Style
	Rule                                       lipgloss.Style
	Header                                     lipgloss.Style
	Bar                                        lipgloss.Style // selection marker column
}

func defaultTheme() Theme {
	accent := lipgloss.Color("3")
	// A band the eye can find on both dark and light terminals; colour 0/8
	// blend into too many themes.
	selBg := lipgloss.AdaptiveColor{Light: "254", Dark: "237"}
	return Theme{
		Text:           lipgloss.NewStyle(),
		Muted:          lipgloss.NewStyle().Foreground(lipgloss.Color("7")).Faint(true),
		Dim:            lipgloss.NewStyle().Foreground(lipgloss.Color("8")),
		Accent:         lipgloss.NewStyle().Foreground(accent),
		User:           lipgloss.NewStyle().Foreground(lipgloss.Color("6")),
		Warn:           lipgloss.NewStyle().Foreground(lipgloss.Color("1")),
		Good:           lipgloss.NewStyle().Foreground(lipgloss.Color("2")),
		Selected:       lipgloss.NewStyle().Background(selBg).Bold(true),
		SelectedAccent: lipgloss.NewStyle().Background(selBg).Foreground(accent).Bold(true),
		Match:          lipgloss.NewStyle().Foreground(accent).Bold(true),
		SelectedMatch:  lipgloss.NewStyle().Background(selBg).Foreground(accent).Bold(true).Underline(true),
		Rule:           lipgloss.NewStyle().Foreground(lipgloss.Color("8")),
		Header:         lipgloss.NewStyle().Foreground(lipgloss.Color("7")).Faint(true),
		Bar:            lipgloss.NewStyle().Foreground(accent).Background(selBg).Bold(true),
	}
}

// ---------------------------------------------------------------------------
// Fixed-width lane helpers (ANSI-aware)
// ---------------------------------------------------------------------------

func width(s string) int { return ansi.StringWidth(s) }

// fit truncates or pads s to exactly w cells, appending an ellipsis when cut.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if width(s) > w {
		if w == 1 {
			return "…"
		}
		return ansi.Truncate(s, w-1, "") + "…"
	}
	return s + strings.Repeat(" ", w-width(s))
}

// rfit right-aligns s in w cells.
func rfit(s string, w int) string {
	if width(s) >= w {
		return ansi.Truncate(s, w, "")
	}
	return strings.Repeat(" ", w-width(s)) + s
}

// fitLeft truncates from the left (for file paths), keeping the tail.
func fitLeft(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if width(s) <= w {
		return s + strings.Repeat(" ", w-width(s))
	}
	r := []rune(s)
	return "…" + string(r[len(r)-(w-1):])
}

// padRight pads s to w cells without truncating.
func padRight(s string, w int) string {
	if width(s) >= w {
		return s
	}
	return s + strings.Repeat(" ", w-width(s))
}

// wrap breaks text into lines of at most w cells on word boundaries.
func wrap(s string, w int) []string {
	if w <= 0 {
		return nil
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			continue
		}
		line := ""
		for _, word := range words {
			for width(word) > w { // hard-break very long tokens
				if line != "" {
					out = append(out, line)
					line = ""
				}
				out = append(out, ansi.Truncate(word, w, ""))
				word = string([]rune(word)[len([]rune(ansi.Truncate(word, w, ""))):])
			}
			switch {
			case line == "":
				line = word
			case width(line)+1+width(word) <= w:
				line += " " + word
			default:
				out = append(out, line)
				line = word
			}
		}
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// clampLines returns at most n lines, marking truncation with an ellipsis.
func clampLines(lines []string, n int) []string {
	if len(lines) <= n || n <= 0 {
		return lines
	}
	out := append([]string{}, lines[:n]...)
	last := out[n-1]
	out[n-1] = ansi.Truncate(last, max(0, width(last)-1), "") + "…"
	return out
}
