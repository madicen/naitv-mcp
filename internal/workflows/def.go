// Package workflows implements deterministic, server-executed workflows.
//
// A context entry with kind="workflow" and a non-empty "steps" field is a
// runnable workflow: an ordered list of executable tool invocations that the
// server runs itself (no model involvement) and summarizes into one compact,
// actionable report. Plain workflow entries without "steps" remain prose and
// are only rendered into the init bundle.
//
// # Defining a runnable workflow
//
//	kind:  workflow
//	name:  quality-gate             (MCP tool name, sanitised: quality_gate)
//	body:  Run all checks on changed files.   (MCP description)
//	fields:
//	  steps:          [{"id":"lint","tool":"lint","args":{"root_path":"{root_path}"}}, ...]
//	  params:         [{"name":"root_path","description":"Project root","required":true}]
//	  timeout:        10m          (optional; total budget, default 10m)
//	  expose_as_tool: true         (optional; default true)
//
// See docs/WORKFLOWS.md for the full step schema and result format.
package workflows

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/madicen/naitv-mcp/internal/tools"
	"github.com/madicen/naitv-mcp/pkg/entry"
)

// DefaultTimeout is the total time budget for a workflow run when the entry
// does not set "timeout".
const DefaultTimeout = 10 * time.Minute

// Step "when" values: whether a step runs, relative to the aggregate outcome
// of the steps before it.
const (
	WhenAlways = "always"
	WhenOK     = "ok"
	WhenFailed = "failed"
)

// Step "on_fail" values.
const (
	OnFailContinue = "continue"
	OnFailStop     = "stop"
)

// Step is one tool invocation within a workflow.
type Step struct {
	ID   string `json:"id"`
	Tool string `json:"tool"`
	// Args is the argument object passed to the tool after placeholder
	// substitution. When nil (the "args" key is absent), the workflow's own
	// arguments are passed through unchanged.
	Args     map[string]any `json:"args,omitempty"`
	When     string         `json:"when,omitempty"`
	OnFail   string         `json:"on_fail,omitempty"`
	Timeout  time.Duration  `json:"-"`
	Optional bool           `json:"optional,omitempty"`
}

type rawStep struct {
	ID       string         `json:"id"`
	Tool     string         `json:"tool"`
	Args     map[string]any `json:"args"`
	When     string         `json:"when"`
	OnFail   string         `json:"on_fail"`
	Timeout  string         `json:"timeout"`
	Optional bool           `json:"optional"`
}

// Def is a runnable workflow parsed from a workflow entry.
type Def struct {
	EntryID string
	// EntryName is the original entry name (used for lookups and reports).
	EntryName string
	// Name is the sanitised MCP tool name derived from the entry name.
	Name         string
	Description  string
	Params       []tools.Param
	Timeout      time.Duration
	ExposeAsTool bool
	Steps        []Step
}

// IsRunnable reports whether e is a workflow entry carrying a "steps" field.
// It does not validate the steps; use ParseDef for that.
func IsRunnable(e entry.Entry) bool {
	return e.Kind == "workflow" && strings.TrimSpace(e.Fields["steps"]) != ""
}

// ParseDef builds a Def from a runnable workflow entry.
func ParseDef(e entry.Entry) (Def, error) {
	if e.Kind != "workflow" {
		return Def{}, fmt.Errorf("entry %q: kind is %q, want workflow", e.Name, e.Kind)
	}
	name := tools.SanitizeName(e.Name)
	if name == "" {
		return Def{}, fmt.Errorf("entry %q: name produces an empty tool name after sanitisation", e.Name)
	}
	steps, err := ParseSteps(e.Fields["steps"])
	if err != nil {
		return Def{}, fmt.Errorf("workflow %q: %w", e.Name, err)
	}
	d := Def{
		EntryID:      e.ID,
		EntryName:    e.Name,
		Name:         name,
		Description:  strings.TrimSpace(e.Body),
		Timeout:      DefaultTimeout,
		ExposeAsTool: true,
		Steps:        steps,
	}
	if ts := strings.TrimSpace(e.Fields["timeout"]); ts != "" {
		dur, err := time.ParseDuration(ts)
		if err != nil || dur <= 0 {
			return Def{}, fmt.Errorf("workflow %q: invalid timeout %q", e.Name, ts)
		}
		d.Timeout = dur
	}
	if ps := strings.TrimSpace(e.Fields["params"]); ps != "" {
		if err := json.Unmarshal([]byte(ps), &d.Params); err != nil {
			return Def{}, fmt.Errorf("workflow %q: invalid params JSON: %w", e.Name, err)
		}
	}
	switch strings.ToLower(strings.TrimSpace(e.Fields["expose_as_tool"])) {
	case "", "true", "1", "yes":
	case "false", "0", "no":
		d.ExposeAsTool = false
	default:
		return Def{}, fmt.Errorf("workflow %q: invalid expose_as_tool %q (want true or false)", e.Name, e.Fields["expose_as_tool"])
	}
	return d, nil
}

// stepRefRE finds {steps.<id>...} references inside step args.
var stepRefRE = regexp.MustCompile(`\{steps\.([A-Za-z0-9_\-]+)`)

// ParseSteps parses and validates the JSON "steps" field: a non-empty array
// of step objects with unique ids, a tool name, valid when/on_fail/timeout
// values, and {steps.<id>...} references that point at earlier steps.
func ParseSteps(raw string) ([]Step, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, fmt.Errorf("steps is empty")
	}
	var rs []rawStep
	if err := json.Unmarshal([]byte(raw), &rs); err != nil {
		return nil, fmt.Errorf("invalid steps JSON: %w", err)
	}
	if len(rs) == 0 {
		return nil, fmt.Errorf("steps must be a non-empty array")
	}
	seen := make(map[string]bool, len(rs))
	steps := make([]Step, 0, len(rs))
	for i, r := range rs {
		id := strings.TrimSpace(r.ID)
		if id == "" {
			return nil, fmt.Errorf("step[%d]: id is required", i)
		}
		if seen[id] {
			return nil, fmt.Errorf("step[%d]: duplicate id %q", i, id)
		}
		if strings.TrimSpace(r.Tool) == "" {
			return nil, fmt.Errorf("step %q: tool is required", id)
		}
		s := Step{
			ID:       id,
			Tool:     strings.TrimSpace(r.Tool),
			Args:     r.Args,
			When:     strings.ToLower(strings.TrimSpace(r.When)),
			OnFail:   strings.ToLower(strings.TrimSpace(r.OnFail)),
			Optional: r.Optional,
		}
		switch s.When {
		case "":
			s.When = WhenAlways
		case WhenAlways, WhenOK, WhenFailed:
		default:
			return nil, fmt.Errorf("step %q: invalid when %q (want always, ok, or failed)", id, r.When)
		}
		switch s.OnFail {
		case "":
			s.OnFail = OnFailContinue
		case OnFailContinue, OnFailStop:
		default:
			return nil, fmt.Errorf("step %q: invalid on_fail %q (want continue or stop)", id, r.OnFail)
		}
		if ts := strings.TrimSpace(r.Timeout); ts != "" {
			dur, err := time.ParseDuration(ts)
			if err != nil || dur <= 0 {
				return nil, fmt.Errorf("step %q: invalid timeout %q", id, r.Timeout)
			}
			s.Timeout = dur
		}
		if s.Args != nil {
			b, _ := json.Marshal(s.Args)
			for _, m := range stepRefRE.FindAllStringSubmatch(string(b), -1) {
				if !seen[m[1]] {
					return nil, fmt.Errorf("step %q: args reference {steps.%s...} which is not an earlier step", id, m[1])
				}
			}
		}
		seen[id] = true
		steps = append(steps, s)
	}
	return steps, nil
}

// ToolNames returns the distinct tool names referenced by the steps.
func (d Def) ToolNames() []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range d.Steps {
		if !seen[s.Tool] {
			seen[s.Tool] = true
			out = append(out, s.Tool)
		}
	}
	return out
}
