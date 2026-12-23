package selene

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const (
	defaultMaxSurvived = 50
	maxAllowedSurvived = 200
	maxOutputBytes     = 16 * 1024

	// Reliability warning thresholds for timeout-skewed mutation runs.
	highTimeoutTotalRatio = 0.15 // >= 15% of all evaluated mutations timed out
	highTimeoutKillRatio  = 0.25 // >= 25% of reported kills were timeouts
)

// MutantFinding represents a single surviving mutation location reported by Selene.
type MutantFinding struct {
	File    string
	Line    int
	Mutator string
	Detail  string
}

// Format returns a compact "file:line:mutator" representation (with optional detail).
func (f MutantFinding) Format() string {
	if f.File != "" && f.Line > 0 && f.Mutator != "" {
		return fmt.Sprintf("%s:%d:%s", f.File, f.Line, f.Mutator)
	}
	if f.File != "" && f.Line > 0 && f.Detail != "" {
		return fmt.Sprintf("%s:%d: %s", f.File, f.Line, f.Detail)
	}
	return f.Detail
}

// ParsedReport holds structured metrics and surviving mutation locations extracted from Selene output.
type ParsedReport struct {
	Structured       bool
	Total            int
	Killed           int
	Timeouts         int
	SurvivedCount    int
	UncoveredCount   int
	MutationScore    string
	TestQualityScore string
	Survived         []MutantFinding
	Timeboxed        bool
}

// Matches Selene v0.4 verbose lines, e.g.:
// internal/safeshell/safeshell.go:ConditionalsBoundary_1714:20-internal/safeshell/safeshell.go:49:8: survived
var seleneVerboseLineRe = regexp.MustCompile(
	`^(.+?):([A-Za-z][A-Za-z0-9]*)_\d+:\d+-(.+?):(\d+):\d+:\s+` +
		`(killed \(timeout\)|killed\b.*|survived \(uncovered\)|survived)\s*$`,
)

// Matches simpler survival lines, e.g.:
// Mutant survived: pkg/calc.go:25: replaced + with -
var simpleSurvivedRe = regexp.MustCompile(
	`(?i)^mutant survived[:\s]+([^:\s]+):(\d+)(?::\s*(.+))?$`,
)

type summarySeen struct {
	total     bool
	killed    bool
	timeouts  bool
	survived  bool
	uncovered bool
}

// ParseReport parses Selene CLI output into structured metrics and surviving file:line:mutator locations.
func ParseReport(raw string) ParsedReport {
	var rep ParsedReport
	var seen summarySeen
	seenSurvived := make(map[string]bool)

	var lineKilled, lineTimeouts, lineSurvived, lineUncovered int

	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		if isTimeboxNotice(trimmed) {
			rep.Timeboxed = true
		}

		if m := seleneVerboseLineRe.FindStringSubmatch(trimmed); m != nil {
			rep.Structured = true
			lineNum, _ := strconv.Atoi(m[4])
			switch status := m[5]; {
			case status == "survived":
				lineSurvived++
				addUniqueFinding(&rep, seenSurvived, MutantFinding{File: m[3], Line: lineNum, Mutator: m[2]})
			case status == "survived (uncovered)":
				lineUncovered++
			case status == "killed (timeout)":
				lineTimeouts++
			case strings.HasPrefix(status, "killed"):
				lineKilled++
			}
			continue
		}

		if m := simpleSurvivedRe.FindStringSubmatch(trimmed); m != nil {
			rep.Structured = true
			lineSurvived++
			lineNum, _ := strconv.Atoi(m[2])
			addUniqueFinding(&rep, seenSurvived, MutantFinding{
				File:   m[1],
				Line:   lineNum,
				Detail: strings.TrimSpace(m[3]),
			})
			continue
		}

		parseSummaryMetric(trimmed, &rep, &seen)
	}

	if !seen.killed && lineKilled > 0 {
		rep.Killed = lineKilled
	}
	if !seen.timeouts && lineTimeouts > 0 {
		rep.Timeouts = lineTimeouts
	}
	if !seen.survived && lineSurvived > 0 {
		rep.SurvivedCount = lineSurvived
	}
	if !seen.uncovered && lineUncovered > 0 {
		rep.UncoveredCount = lineUncovered
	}
	if !seen.total {
		rep.Total = rep.Killed + rep.Timeouts + rep.SurvivedCount + rep.UncoveredCount
	}

	return rep
}

func isTimeboxNotice(line string) bool {
	lower := strings.ToLower(line)
	return strings.Contains(lower, "timebox") &&
		(strings.Contains(lower, "reached") || strings.Contains(lower, "expired") || strings.Contains(lower, "stopping"))
}

func addUniqueFinding(rep *ParsedReport, seen map[string]bool, finding MutantFinding) {
	key := finding.Format()
	if !seen[key] {
		seen[key] = true
		rep.Survived = append(rep.Survived, finding)
	}
}

func parseSummaryMetric(trimmed string, rep *ParsedReport, seen *summarySeen) {
	switch {
	case strings.HasPrefix(trimmed, "Total mutations:"):
		if v, ok := parseIntMetric(trimmed, "Total mutations:"); ok {
			rep.Structured = true
			rep.Total = v
			seen.total = true
		}
	case strings.HasPrefix(trimmed, "Killed:"):
		if v, ok := parseIntMetric(trimmed, "Killed:"); ok {
			rep.Structured = true
			rep.Killed = v
			seen.killed = true
		}
	case strings.HasPrefix(trimmed, "Timeouts:"):
		if v, ok := parseIntMetric(trimmed, "Timeouts:"); ok {
			rep.Structured = true
			rep.Timeouts = v
			seen.timeouts = true
		}
	case strings.HasPrefix(trimmed, "Survived:"):
		if v, ok := parseIntMetric(trimmed, "Survived:"); ok {
			rep.Structured = true
			rep.SurvivedCount = v
			seen.survived = true
		}
	case strings.HasPrefix(trimmed, "Uncovered:"):
		if v, ok := parseIntMetric(trimmed, "Uncovered:"); ok {
			rep.Structured = true
			rep.UncoveredCount = v
			seen.uncovered = true
		}
	case strings.HasPrefix(trimmed, "Mutation Score:"):
		if v, ok := parseStringMetric(trimmed, "Mutation Score:"); ok {
			rep.Structured = true
			rep.MutationScore = v
		}
	case strings.HasPrefix(trimmed, "Test Quality Score:"):
		if v, ok := parseStringMetric(trimmed, "Test Quality Score:"); ok {
			rep.Structured = true
			rep.TestQualityScore = v
		}
	}
}

// HighTimeoutWarning returns an explicit plain-English reliability warning when timeouts
// represent a high fraction of evaluated mutations or reported kills.
func (r ParsedReport) HighTimeoutWarning() string {
	if r.Timeouts <= 0 {
		return ""
	}
	denom := r.Total
	if denom <= 0 {
		denom = r.Killed + r.Timeouts + r.SurvivedCount + r.UncoveredCount
	}
	if denom <= 0 {
		return ""
	}

	timeoutRate := float64(r.Timeouts) / float64(denom)
	killsWithTimeouts := r.Killed + r.Timeouts
	timeoutKillShare := 0.0
	if killsWithTimeouts > 0 {
		timeoutKillShare = float64(r.Timeouts) / float64(killsWithTimeouts)
	}

	if timeoutRate < highTimeoutTotalRatio && timeoutKillShare < highTimeoutKillRatio {
		return ""
	}

	nonTimeoutRate := float64(r.Killed) * 100.0 / float64(denom)
	return fmt.Sprintf(
		"⚠️ Reliability warning: %d of %d mutations (%.1f%%) timed out (%.1f%% of reported kills). "+
			"High timeout rates can inflate mutation scores under CPU contention. "+
			"Non-timeout kill rate: %.1f%% (%d/%d). "+
			"Re-run with fewer workers (for example, workers=2), a longer test_timeout, or a narrower packages target.",
		r.Timeouts, denom, timeoutRate*100.0, timeoutKillShare*100.0,
		nonTimeoutRate, r.Killed, denom,
	)
}

// FormatReport renders a concise, bounded plain-English summary of Selene results.
func FormatReport(rep ParsedReport, rawFiltered string, runErr error, hitDeadline bool, maxSurvived int) string {
	if maxSurvived <= 0 {
		maxSurvived = defaultMaxSurvived
	}
	if maxSurvived > maxAllowedSurvived {
		maxSurvived = maxAllowedSurvived
	}

	if !rep.Structured {
		return formatUnstructuredOutput(rawFiltered, runErr, hitDeadline)
	}

	var sb strings.Builder
	switch {
	case hitDeadline || rep.Timeboxed:
		sb.WriteString("⏱️ Mutation testing stopped at timebox (partial results):\n\n")
	case runErr != nil || rep.SurvivedCount > 0 || len(rep.Survived) > 0:
		sb.WriteString("🧬 Mutation testing results:\n\n")
	default:
		sb.WriteString("✅ Mutation testing results:\n\n")
	}

	// Compact metrics block
	if rep.Total > 0 {
		fmt.Fprintf(&sb, "Summary: %d total | %d killed | %d timeouts | %d survived | %d uncovered\n",
			rep.Total, rep.Killed, rep.Timeouts, rep.SurvivedCount, rep.UncoveredCount)
	}
	if rep.MutationScore != "" {
		fmt.Fprintf(&sb, "Mutation Score: %s\n", rep.MutationScore)
	}
	if rep.Timeouts > 0 && rep.Total > 0 {
		fmt.Fprintf(&sb, "Non-timeout Kill Rate: %.2f%% (%d/%d)\n",
			float64(rep.Killed)*100.0/float64(rep.Total), rep.Killed, rep.Total)
	}
	if rep.TestQualityScore != "" {
		fmt.Fprintf(&sb, "Test Quality Score: %s\n", rep.TestQualityScore)
	}

	if warn := rep.HighTimeoutWarning(); warn != "" {
		sb.WriteString("\n")
		sb.WriteString(warn)
		sb.WriteString("\n")
	}

	if hitDeadline || rep.Timeboxed {
		sb.WriteString("\nNote: Run stopped early at the timebox limit. " +
			"Narrow `packages` or raise `timebox` for full results.\n")
	}

	if len(rep.Survived) > 0 {
		shown := len(rep.Survived)
		truncated := 0
		if shown > maxSurvived {
			truncated = shown - maxSurvived
			shown = maxSurvived
		}
		fmt.Fprintf(&sb, "\nSurviving mutations (showing %d of %d):\n", shown, len(rep.Survived))
		for i := 0; i < shown; i++ {
			fmt.Fprintf(&sb, "- %s\n", rep.Survived[i].Format())
		}
		if truncated > 0 {
			fmt.Fprintf(&sb, "... and %d more surviving mutations (narrow `packages` or raise `max_survived` up to %d).\n",
				truncated, maxAllowedSurvived)
		}
	} else if rep.SurvivedCount > 0 {
		fmt.Fprintf(&sb,
			"\n%d mutations survived (run without `-json` to list file:line:mutator locations).\n",
			rep.SurvivedCount)
	}

	if rep.UncoveredCount > 0 {
		fmt.Fprintf(&sb, "\nUncovered mutations: %d (no test executed those lines).\n", rep.UncoveredCount)
	}

	return boundOutput(strings.TrimSpace(sb.String()), maxOutputBytes)
}

func formatUnstructuredOutput(rawFiltered string, runErr error, hitDeadline bool) string {
	var sb strings.Builder
	switch {
	case hitDeadline:
		sb.WriteString("⏱️ Mutation testing stopped at timebox before producing structured results.")
		if rawFiltered != "" {
			sb.WriteString("\n\n")
			sb.WriteString(rawFiltered)
		}
		sb.WriteString("\n\nRecovery: narrow `packages`, lower `workers`, or increase `timebox`.")
	case runErr != nil && rawFiltered == "":
		fmt.Fprintf(&sb, "mutation testing failed to run: %v", runErr)
	case rawFiltered == "":
		sb.WriteString("✅ All mutations were caught by tests.")
	case runErr != nil:
		fmt.Fprintf(&sb, "🧬 Mutation testing results:\n%v\n%s", runErr, rawFiltered)
	default:
		fmt.Fprintf(&sb, "✅ Mutation testing results:\n\n%s", rawFiltered)
	}
	return boundOutput(strings.TrimSpace(sb.String()), maxOutputBytes)
}

func boundOutput(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const notice = "\n... (output truncated to fit budget; narrow `packages` to inspect specific files)"
	cutoff := maxBytes - len(notice)
	if cutoff < 0 {
		cutoff = 0
	}
	// Avoid slicing mid-UTF-8 rune or mid-line when possible.
	truncated := s[:cutoff]
	if idx := strings.LastIndex(truncated, "\n"); idx > cutoff/2 {
		truncated = truncated[:idx]
	}
	return strings.TrimRight(truncated, "\n") + notice
}

func parseIntMetric(line, prefix string) (int, bool) {
	if !strings.HasPrefix(line, prefix) {
		return 0, false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.Atoi(fields[0])
	if err != nil {
		return 0, false
	}
	return v, true
}

func parseStringMetric(line, prefix string) (string, bool) {
	if !strings.HasPrefix(line, prefix) {
		return "", false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(line, prefix))
	if rest == "" {
		return "", false
	}
	return rest, true
}
