package workflows

import (
	"fmt"
	"strings"
)

// MaxReportFindings caps the number of findings listed in Result.Report.
const MaxReportFindings = 40

func summarize(r Result) string {
	var ran, failedSteps, skipped int
	for _, s := range r.Steps {
		switch {
		case s.Skipped:
			skipped++
		default:
			ran++
		}
		if s.Error != "" && !s.optional {
			failedSteps++
		}
	}
	var errs, warns int
	files := map[string]bool{}
	for _, f := range r.Findings {
		switch f.Severity {
		case "error":
			errs++
		case "warning":
			warns++
		}
		files[f.Path] = true
	}
	parts := []string{fmt.Sprintf("%d step(s) ran", ran)}
	if skipped > 0 {
		parts = append(parts, fmt.Sprintf("%d skipped", skipped))
	}
	if failedSteps > 0 {
		parts = append(parts, fmt.Sprintf("%d failed", failedSteps))
	}
	status := "passed"
	if !r.OK {
		status = "failed"
	}
	s := fmt.Sprintf("%s %s: %s", r.Workflow, status, strings.Join(parts, ", "))
	if len(r.Findings) > 0 {
		s += fmt.Sprintf("; %d finding(s) (%d error, %d warning) in %d file(s)", len(r.Findings), errs, warns, len(files))
	}
	return s
}

// renderReport builds a terse markdown report meant for weak models: either
// "All checks passed." or a numbered, file-grouped fix list, followed by
// failed steps and any collected context.
func renderReport(r Result) string {
	var sb strings.Builder
	if r.OK {
		sb.WriteString("All checks passed.\n")
	} else {
		var blocking []Finding
		for _, f := range r.Findings {
			if isBlocking(f.Severity) {
				blocking = append(blocking, f)
			}
		}
		if len(blocking) > 0 {
			fmt.Fprintf(&sb, "Fix these %d issue(s), in order:\n", len(blocking))
			prev := ""
			for i, f := range blocking {
				if i == MaxReportFindings {
					fmt.Fprintf(&sb, "(%d more)\n", len(blocking)-MaxReportFindings)
					break
				}
				if i > 0 && f.Path != prev {
					sb.WriteString("\n")
				}
				prev = f.Path
				fmt.Fprintf(&sb, "%d. %s\n", i+1, formatFinding(f))
			}
		}
		var failedSteps []StepResult
		for _, s := range r.Steps {
			if s.Error != "" && !s.optional {
				failedSteps = append(failedSteps, s)
			}
		}
		if len(failedSteps) > 0 {
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString("Failed steps:\n")
			for _, s := range failedSteps {
				fmt.Fprintf(&sb, "- %s (%s): %s\n", s.ID, s.Tool, s.Error)
			}
		}
		if sb.Len() == 0 {
			sb.WriteString("Checks failed.\n")
		}
	}
	if len(r.Contexts) > 0 {
		sb.WriteString("\nContext:\n")
		for _, c := range r.Contexts {
			fmt.Fprintf(&sb, "[%s]\n%s\n", c.Source, c.Context)
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

func formatFinding(f Finding) string {
	loc := f.Path
	if loc == "" {
		loc = "(no file)"
	}
	if f.Line > 0 {
		loc = fmt.Sprintf("%s:%d", loc, f.Line)
	}
	var sb strings.Builder
	sb.WriteString(loc)
	if f.Rule != "" {
		fmt.Fprintf(&sb, " [%s]", f.Rule)
	}
	if f.Message != "" {
		sb.WriteString(" " + f.Message)
	}
	if f.FixHint != "" {
		sb.WriteString(" — FIX: " + f.FixHint)
	}
	return sb.String()
}
