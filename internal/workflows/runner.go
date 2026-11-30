package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/madicen/naitv-mcp/internal/tools"
)

// maxTextOutput caps how much raw text output is kept per step.
const maxTextOutput = 4000

// Finding is one actionable issue reported by a step's JSON output.
type Finding struct {
	Path     string `json:"path"`
	Line     int    `json:"line,omitempty"`
	Rule     string `json:"rule,omitempty"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	FixHint  string `json:"fix_hint,omitempty"`
	Source   string `json:"source"`
}

// Context is a free-form "context" string emitted by a step.
type Context struct {
	Source  string `json:"source"`
	Context string `json:"context"`
}

// StepResult records the outcome of one step.
type StepResult struct {
	ID         string `json:"id"`
	Tool       string `json:"tool"`
	OK         bool   `json:"ok"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	Skipped    bool   `json:"skipped"`
	// Note explains why a step was skipped.
	Note   string `json:"note,omitempty"`
	Error  string `json:"error,omitempty"`
	Output any    `json:"output,omitempty"`

	optional bool
}

// Result is the aggregate outcome of a workflow run.
type Result struct {
	Workflow string       `json:"workflow"`
	OK       bool         `json:"ok"`
	Summary  string       `json:"summary"`
	Findings []Finding    `json:"findings"`
	Contexts []Context    `json:"contexts"`
	Steps    []StepResult `json:"steps"`
	Report   string       `json:"report"`
}

// JSON returns the result as indented JSON.
func (r Result) JSON() string {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Sprintf(`{"workflow":%q,"ok":false,"error":%q}`, r.Workflow, err.Error())
	}
	return string(b)
}

// ErrInvalidArgs is wrapped by Run when required workflow params are missing.
var ErrInvalidArgs = errors.New("invalid workflow arguments")

// Run executes wf with the given arguments, resolving step tools among defs
// (typically tools.ListDefs). The returned error is non-nil only for runner
// failures (bad arguments); tool failures and findings are reported in the
// Result with OK=false.
func Run(ctx context.Context, wf Def, args map[string]any, defs []tools.Def) (Result, error) {
	if args == nil {
		args = map[string]any{}
	}
	var missing []string
	for _, p := range wf.Params {
		if !p.Required {
			continue
		}
		if v, ok := args[p.Name]; !ok || v == nil || v == "" {
			missing = append(missing, p.Name)
		}
	}
	if len(missing) > 0 {
		return Result{Workflow: wf.EntryName}, fmt.Errorf("%w: workflow %q missing required param(s): %s",
			ErrInvalidArgs, wf.EntryName, strings.Join(missing, ", "))
	}

	timeout := wf.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	byName := make(map[string]tools.Def, len(defs))
	for _, d := range defs {
		byName[d.Name] = d
	}

	sc := scope{args: args, steps: map[string]any{}}
	agg := newAggregator()
	failed := false // aggregate so far: any non-optional step error or blocking finding
	stopAfter := "" // id of the step that triggered on_fail=stop
	res := Result{Workflow: wf.EntryName}

	for _, step := range wf.Steps {
		sr := StepResult{ID: step.ID, Tool: step.Tool, OK: true, optional: step.Optional}
		switch {
		case stopAfter != "":
			sr.Skipped, sr.Note = true, fmt.Sprintf("step %q failed with on_fail=stop", stopAfter)
		case ctx.Err() != nil:
			sr.OK, sr.Skipped, sr.Error = false, true, "workflow timeout exceeded"
		case step.When == WhenOK && failed:
			sr.Skipped, sr.Note = true, "when=ok and an earlier step failed"
		case step.When == WhenFailed && !failed:
			sr.Skipped, sr.Note = true, "when=failed and no earlier step failed"
		default:
			sr = runStep(ctx, step, sc, byName, agg)
		}
		if !sr.OK {
			if !sr.optional {
				failed = true
			}
			if !sr.Skipped && step.OnFail == OnFailStop {
				stopAfter = step.ID
			}
		}
		if agg.blocking() {
			failed = true
		}
		if sr.Output != nil {
			sc.steps[step.ID] = sr.Output
		}
		res.Steps = append(res.Steps, sr)
	}

	res.Findings = agg.sortedFindings()
	res.Contexts = agg.contexts
	res.OK = true
	for _, s := range res.Steps {
		if s.Error != "" && !s.optional {
			res.OK = false
		}
	}
	if agg.blocking() {
		res.OK = false
	}
	res.Summary = summarize(res)
	res.Report = renderReport(res)
	return res, nil
}

func runStep(ctx context.Context, step Step, sc scope, byName map[string]tools.Def, agg *aggregator) StepResult {
	sr := StepResult{ID: step.ID, Tool: step.Tool, OK: true, optional: step.Optional}

	def, ok := byName[tools.SanitizeName(step.Tool)]
	if !ok || def.Disabled {
		reason := "not installed or not active"
		if ok {
			reason = "disabled"
		}
		if step.Optional {
			sr.Skipped, sr.Note = true, fmt.Sprintf("optional tool %q %s", step.Tool, reason)
			return sr
		}
		sr.OK, sr.Error = false, fmt.Sprintf("tool %q %s", step.Tool, reason)
		return sr
	}
	if step.Timeout > 0 {
		def.Timeout = step.Timeout
	}

	var args map[string]any
	if step.Args == nil {
		args = make(map[string]any, len(sc.args))
		for k, v := range sc.args {
			args[k] = v
		}
	} else {
		args = sc.substituteArgs(step.Args)
	}

	var r tools.Result
	if def.IsJSON() {
		r = tools.RunJSON(ctx, def, args)
	} else {
		strArgs := make(map[string]string, len(args))
		for k, v := range args {
			strArgs[k] = stringify(v)
		}
		r = tools.Run(ctx, def, strArgs)
	}
	sr.ExitCode = r.ExitCode
	sr.DurationMS = r.Duration.Milliseconds()

	parsed, isJSON := parseOutput(r.Stdout)
	if isJSON {
		sr.Output = parsed
	} else if s := strings.TrimSpace(r.Stdout); s != "" {
		sr.Output = truncate(s, maxTextOutput)
	}

	stepBlocking := false
	if isJSON {
		stepBlocking = agg.collect(step.Tool, parsed)
	}

	switch {
	case r.Error != "":
		sr.Error = r.Error
		if ctx.Err() != nil {
			sr.Error = "workflow timeout exceeded"
		}
	case r.ExitCode != 0 && !stepBlocking:
		// A non-zero exit explained by blocking findings is not an execution
		// error (linters commonly exit 1 when they report issues).
		sr.Error = fmt.Sprintf("exit code %d", r.ExitCode)
		if s := firstLine(r.Stderr); s != "" {
			sr.Error += ": " + s
		}
	}
	sr.OK = sr.Error == "" && !stepBlocking
	return sr
}

func parseOutput(stdout string) (any, bool) {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" || !json.Valid([]byte(trimmed)) {
		return nil, false
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
		return nil, false
	}
	return v, true
}

type findingKey struct {
	path string
	line int
	rule string
}

type aggregator struct {
	findings []Finding
	seen     map[findingKey]bool
	contexts []Context
}

func newAggregator() *aggregator {
	return &aggregator{seen: map[findingKey]bool{}, findings: []Finding{}, contexts: []Context{}}
}

// collect extracts findings and context from a step's JSON output. It returns
// true when the output contained at least one blocking (error/warning) finding.
func (a *aggregator) collect(source string, out any) bool {
	obj, ok := out.(map[string]any)
	if !ok {
		return false
	}
	if c, ok := obj["context"].(string); ok && strings.TrimSpace(c) != "" {
		a.contexts = append(a.contexts, Context{Source: source, Context: strings.TrimSpace(c)})
	}
	list, _ := obj["findings"].([]any)
	blocking := false
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		f := Finding{
			Path:     str(m["path"]),
			Line:     toInt(m["line"]),
			Rule:     str(m["rule"]),
			Severity: normalizeSeverity(str(m["severity"])),
			Message:  str(m["message"]),
			FixHint:  str(m["fix_hint"]),
			Source:   source,
		}
		if isBlocking(f.Severity) {
			blocking = true
		}
		k := findingKey{f.Path, f.Line, f.Rule}
		if a.seen[k] {
			continue
		}
		a.seen[k] = true
		a.findings = append(a.findings, f)
	}
	return blocking
}

func (a *aggregator) blocking() bool {
	for _, f := range a.findings {
		if isBlocking(f.Severity) {
			return true
		}
	}
	return false
}

func (a *aggregator) sortedFindings() []Finding {
	out := append([]Finding{}, a.findings...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		return out[i].Rule < out[j].Rule
	})
	return out
}

// normalizeSeverity lowercases and canonicalizes severities. A missing
// severity is treated as "warning" (a reported finding is assumed actionable).
func normalizeSeverity(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "":
		return "warning"
	case "warn":
		return "warning"
	case "err", "fatal", "critical":
		return "error"
	}
	return s
}

func isBlocking(sev string) bool { return sev == "error" || sev == "warning" }

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case nil:
		return ""
	default:
		return stringify(t)
	}
}

func toInt(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	}
	return 0
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n…(truncated)"
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return truncate(s, 200)
}
