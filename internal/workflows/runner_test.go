package workflows

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/madicen/naitv-mcp/internal/tools"
)

func jsonTool(name, script string) tools.Def {
	return tools.Def{Name: name, Exec: script, IOMode: tools.IOModeJSON, Timeout: 5 * time.Second}
}

// Test tool fixtures (sh -c scripts, as in the executor tests).
var fixtures = []tools.Def{
	// echo: returns its stdin args object.
	jsonTool("echo", `cat`),
	jsonTool("lint", `cat >/dev/null; echo '{"findings":[`+
		`{"path":"b.go","line":3,"rule":"R1","severity":"error","message":"bad thing","fix_hint":"do x"},`+
		`{"path":"a.go","line":9,"rule":"R2","severity":"WARN","message":"meh"},`+
		`{"path":"a.go","line":1,"rule":"R3","severity":"info","message":"fyi"}]}'`),
	// vet duplicates b.go:3 R1 to exercise dedupe.
	jsonTool("vet", `cat >/dev/null; echo '{"findings":[{"path":"b.go","line":3,"rule":"R1","severity":"error","message":"dup"}]}'`),
	jsonTool("clean", `cat >/dev/null; echo '{"findings":[],"context":"symbol Foo defined in a.go:10"}'`),
	jsonTool("info_only", `cat >/dev/null; echo '{"findings":[{"path":"c.go","line":1,"rule":"I","severity":"info","message":"note"}]}'`),
	jsonTool("boom", `cat >/dev/null; echo oops >&2; exit 3`),
	// lint_exit1 reports findings and exits 1 like many linters.
	jsonTool("lint_exit1", `cat >/dev/null; echo '{"findings":[{"path":"d.go","line":2,"rule":"L","severity":"error","message":"x"}]}'; exit 1`),
	jsonTool("slow", `sleep 5; echo '{}'`),
	{Name: "say", Exec: `echo hello {who}`, IOMode: tools.IOModeText, Timeout: 5 * time.Second},
	{Name: "off", Exec: `echo '{}'`, IOMode: tools.IOModeJSON, Timeout: 5 * time.Second, Disabled: true},
}

func mustSteps(t *testing.T, raw string) []Step {
	t.Helper()
	s, err := ParseSteps(raw)
	if err != nil {
		t.Fatalf("ParseSteps: %v", err)
	}
	return s
}

func run(t *testing.T, steps string, args map[string]any) Result {
	t.Helper()
	wf := Def{EntryName: "wf", Name: "wf", Timeout: 30 * time.Second, Steps: mustSteps(t, steps)}
	res, err := Run(context.Background(), wf, args, fixtures)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res
}

func stepByID(t *testing.T, r Result, id string) StepResult {
	t.Helper()
	for _, s := range r.Steps {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("step %q not in result", id)
	return StepResult{}
}

func TestRun_WhenAndOnFail(t *testing.T) {
	cases := []struct {
		name    string
		steps   string
		wantOK  bool
		ran     []string
		skipped []string
	}{
		{
			name:   "all clean",
			steps:  `[{"id":"a","tool":"clean"},{"id":"b","tool":"echo","when":"ok"},{"id":"c","tool":"echo","when":"failed"}]`,
			wantOK: true, ran: []string{"a", "b"}, skipped: []string{"c"},
		},
		{
			name:   "findings flip aggregate to failed",
			steps:  `[{"id":"a","tool":"lint"},{"id":"b","tool":"echo","when":"ok"},{"id":"c","tool":"echo","when":"failed"},{"id":"d","tool":"echo"}]`,
			wantOK: false, ran: []string{"a", "c", "d"}, skipped: []string{"b"},
		},
		{
			name:   "on_fail stop skips the rest",
			steps:  `[{"id":"a","tool":"boom","on_fail":"stop"},{"id":"b","tool":"clean"},{"id":"c","tool":"echo","when":"failed"}]`,
			wantOK: false, ran: []string{"a"}, skipped: []string{"b", "c"},
		},
		{
			name:   "on_fail continue keeps going",
			steps:  `[{"id":"a","tool":"boom"},{"id":"b","tool":"clean"}]`,
			wantOK: false, ran: []string{"a", "b"},
		},
		{
			name:   "info findings do not fail",
			steps:  `[{"id":"a","tool":"info_only"},{"id":"b","tool":"echo","when":"ok"}]`,
			wantOK: true, ran: []string{"a", "b"},
		},
		{
			name:   "optional missing tool is skipped with a note",
			steps:  `[{"id":"a","tool":"not-installed","optional":true},{"id":"b","tool":"off","optional":true},{"id":"c","tool":"clean","when":"ok"}]`,
			wantOK: true, ran: []string{"c"}, skipped: []string{"a", "b"},
		},
		{
			name:   "required missing tool fails",
			steps:  `[{"id":"a","tool":"not-installed"},{"id":"b","tool":"clean","when":"ok"}]`,
			wantOK: false, skipped: []string{"b"},
		},
		{
			name:   "findings with non-zero exit are not an execution error",
			steps:  `[{"id":"a","tool":"lint_exit1"}]`,
			wantOK: false, ran: []string{"a"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := run(t, tc.steps, nil)
			if res.OK != tc.wantOK {
				t.Fatalf("OK = %v, want %v\n%s", res.OK, tc.wantOK, res.JSON())
			}
			for _, id := range tc.ran {
				if s := stepByID(t, res, id); s.Skipped {
					t.Errorf("step %s skipped (%s), want ran", id, s.Note)
				}
			}
			for _, id := range tc.skipped {
				s := stepByID(t, res, id)
				if !s.Skipped {
					t.Errorf("step %s ran, want skipped", id)
				}
			}
		})
	}
}

func TestRun_StepErrorsAndOptionalNotes(t *testing.T) {
	res := run(t, `[{"id":"a","tool":"boom"},{"id":"m","tool":"missing","optional":true},{"id":"x","tool":"lint_exit1"}]`, nil)
	a := stepByID(t, res, "a")
	if a.OK || a.ExitCode != 3 || !strings.Contains(a.Error, "exit code 3: oops") {
		t.Fatalf("boom step = %#v", a)
	}
	m := stepByID(t, res, "m")
	if !m.Skipped || !m.OK || !strings.Contains(m.Note, "not installed") || m.Error != "" {
		t.Fatalf("optional step = %#v", m)
	}
	x := stepByID(t, res, "x")
	if x.OK || x.Error != "" || x.ExitCode != 1 {
		t.Fatalf("lint_exit1 step = %#v", x)
	}
	if !strings.Contains(res.Report, "Failed steps:\n- a (boom): exit code 3: oops") {
		t.Fatalf("report missing failed step:\n%s", res.Report)
	}
}

func TestRun_PlaceholdersFlowIntoTools(t *testing.T) {
	res := run(t, `[
		{"id":"first","tool":"echo","args":{"root":"{root_path}","paths":"{paths}","label":"in {root_path}"}},
		{"id":"second","tool":"echo","args":{"from_prev":"{steps.first.paths.1}","all":"{steps.first}"}},
		{"id":"pass","tool":"echo"},
		{"id":"txt","tool":"say","args":{"who":"{steps.first.root}"}}
	]`, map[string]any{"root_path": "/repo", "paths": []any{"a.go", "b.go"}})

	first := stepByID(t, res, "first").Output.(map[string]any)
	if first["root"] != "/repo" || first["label"] != "in /repo" {
		t.Fatalf("first output = %#v", first)
	}
	if ps, ok := first["paths"].([]any); !ok || len(ps) != 2 {
		t.Fatalf("paths not passed raw: %#v", first["paths"])
	}
	second := stepByID(t, res, "second").Output.(map[string]any)
	if second["from_prev"] != "b.go" {
		t.Fatalf("step ref = %#v", second)
	}
	if _, ok := second["all"].(map[string]any); !ok {
		t.Fatalf("whole-step ref not an object: %#v", second["all"])
	}
	pass := stepByID(t, res, "pass").Output.(map[string]any)
	if pass["root_path"] != "/repo" {
		t.Fatalf("args not passed through when step args absent: %#v", pass)
	}
	if out := stepByID(t, res, "txt").Output; out != "hello /repo" {
		t.Fatalf("text step output = %#v", out)
	}
	if !res.OK || res.Report != "All checks passed." {
		t.Fatalf("res = %s", res.JSON())
	}
}

func TestRun_AggregationDedupeAndReport(t *testing.T) {
	res := run(t, `[{"id":"lint","tool":"lint"},{"id":"vet","tool":"vet"},{"id":"ctx","tool":"clean"}]`, nil)
	if res.OK {
		t.Fatal("expected not ok")
	}
	if len(res.Findings) != 3 {
		t.Fatalf("findings = %#v", res.Findings)
	}
	order := []string{"a.go:1", "a.go:9", "b.go:3"}
	for i, f := range res.Findings {
		if got := fmt.Sprintf("%s:%d", f.Path, f.Line); got != order[i] {
			t.Fatalf("finding %d = %s, want %s", i, got, order[i])
		}
	}
	if b := res.Findings[2]; b.Source != "lint" || b.Message != "bad thing" {
		t.Fatalf("dedupe kept wrong finding: %#v", b)
	}
	if res.Findings[1].Severity != "warning" {
		t.Fatalf("WARN not normalized: %#v", res.Findings[1])
	}
	if len(res.Contexts) != 1 || res.Contexts[0].Source != "clean" {
		t.Fatalf("contexts = %#v", res.Contexts)
	}
	want := "Fix these 2 issue(s), in order:\n" +
		"1. a.go:9 [R2] meh\n" +
		"\n" +
		"2. b.go:3 [R1] bad thing — FIX: do x\n" +
		"\n" +
		"Context:\n[clean]\nsymbol Foo defined in a.go:10"
	if res.Report != want {
		t.Fatalf("report:\n%s\n--- want:\n%s", res.Report, want)
	}
	if !strings.Contains(res.Summary, "3 finding(s) (1 error, 1 warning)") {
		t.Fatalf("summary = %q", res.Summary)
	}

	var decoded map[string]any
	if err := json.Unmarshal([]byte(res.JSON()), &decoded); err != nil {
		t.Fatalf("result JSON: %v", err)
	}
	for _, k := range []string{"workflow", "ok", "summary", "findings", "contexts", "steps", "report"} {
		if _, ok := decoded[k]; !ok {
			t.Errorf("result JSON missing %q", k)
		}
	}
}

func TestRenderReport_Cap(t *testing.T) {
	r := Result{Workflow: "wf"}
	for i := 0; i < MaxReportFindings+5; i++ {
		r.Findings = append(r.Findings, Finding{Path: "x.go", Line: i + 1, Rule: "R", Severity: "error", Message: "m"})
	}
	rep := renderReport(r)
	if !strings.Contains(rep, "40. x.go:40") || strings.Contains(rep, "41. ") || !strings.Contains(rep, "(5 more)") {
		t.Fatalf("report cap wrong:\n%s", rep)
	}
}

func TestRun_Timeouts(t *testing.T) {
	t.Run("step timeout", func(t *testing.T) {
		res := run(t, `[{"id":"s","tool":"slow","timeout":"200ms"},{"id":"after","tool":"clean"}]`, nil)
		s := stepByID(t, res, "s")
		if s.OK || !strings.Contains(s.Error, "timed out") {
			t.Fatalf("slow step = %#v", s)
		}
		if stepByID(t, res, "after").Skipped || res.OK {
			t.Fatalf("res = %s", res.JSON())
		}
	})
	t.Run("workflow timeout", func(t *testing.T) {
		wf := Def{EntryName: "wf", Timeout: 200 * time.Millisecond, Steps: mustSteps(t, `[{"id":"s","tool":"slow"},{"id":"after","tool":"clean"}]`)}
		start := time.Now()
		res, err := Run(context.Background(), wf, nil, fixtures)
		if err != nil {
			t.Fatal(err)
		}
		if time.Since(start) > 3*time.Second {
			t.Fatal("workflow timeout not enforced")
		}
		if s := stepByID(t, res, "s"); s.Error != "workflow timeout exceeded" {
			t.Fatalf("slow step = %#v", s)
		}
		if a := stepByID(t, res, "after"); !a.Skipped || a.Error == "" {
			t.Fatalf("after step = %#v", a)
		}
		if res.OK {
			t.Fatal("expected not ok")
		}
	})
}

func TestRun_RequiredParams(t *testing.T) {
	wf := Def{
		EntryName: "wf",
		Params:    []tools.Param{{Name: "root_path", Required: true}},
		Steps:     mustSteps(t, `[{"id":"a","tool":"echo"}]`),
	}
	_, err := Run(context.Background(), wf, map[string]any{}, fixtures)
	if !errors.Is(err, ErrInvalidArgs) || !strings.Contains(err.Error(), "root_path") {
		t.Fatalf("err = %v", err)
	}
	if _, err := Run(context.Background(), wf, map[string]any{"root_path": "/x"}, fixtures); err != nil {
		t.Fatalf("Run: %v", err)
	}
}
