package workflows

import (
	"strings"
	"testing"
	"time"

	"github.com/madicen/naitv-mcp/pkg/entry"
)

func TestParseSteps(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr string
		check   func(t *testing.T, steps []Step)
	}{
		{name: "empty", raw: "  ", wantErr: "empty"},
		{name: "empty array", raw: "[]", wantErr: "non-empty"},
		{name: "not json", raw: "[{", wantErr: "invalid steps JSON"},
		{name: "missing id", raw: `[{"tool":"lint"}]`, wantErr: "id is required"},
		{name: "missing tool", raw: `[{"id":"a"}]`, wantErr: "tool is required"},
		{name: "duplicate id", raw: `[{"id":"a","tool":"x"},{"id":"a","tool":"y"}]`, wantErr: `duplicate id "a"`},
		{name: "bad when", raw: `[{"id":"a","tool":"x","when":"sometimes"}]`, wantErr: "invalid when"},
		{name: "bad on_fail", raw: `[{"id":"a","tool":"x","on_fail":"explode"}]`, wantErr: "invalid on_fail"},
		{name: "bad timeout", raw: `[{"id":"a","tool":"x","timeout":"soon"}]`, wantErr: "invalid timeout"},
		{name: "forward step ref", raw: `[{"id":"a","tool":"x","args":{"v":"{steps.b.x}"}},{"id":"b","tool":"y"}]`, wantErr: "not an earlier step"},
		{
			name: "defaults and overrides",
			raw:  `[{"id":"a","tool":"x"},{"id":"b","tool":"y","when":"FAILED","on_fail":"stop","timeout":"2s","optional":true,"args":{"v":"{steps.a.out}"}}]`,
			check: func(t *testing.T, steps []Step) {
				if len(steps) != 2 {
					t.Fatalf("len = %d", len(steps))
				}
				a, b := steps[0], steps[1]
				if a.When != WhenAlways || a.OnFail != OnFailContinue || a.Args != nil || a.Timeout != 0 {
					t.Fatalf("defaults wrong: %#v", a)
				}
				if b.When != WhenFailed || b.OnFail != OnFailStop || b.Timeout != 2*time.Second || !b.Optional || b.Args["v"] != "{steps.a.out}" {
					t.Fatalf("overrides wrong: %#v", b)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps, err := ParseSteps(tc.raw)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseSteps: %v", err)
			}
			tc.check(t, steps)
		})
	}
}

func TestParseDef(t *testing.T) {
	base := func(fields map[string]string) entry.Entry {
		f := map[string]string{"steps": `[{"id":"a","tool":"lint"}]`}
		for k, v := range fields {
			f[k] = v
		}
		return entry.Entry{Kind: "workflow", Name: "Quality Gate", Body: "Run checks.\nMore.", Fields: f}
	}

	d, err := ParseDef(base(nil))
	if err != nil {
		t.Fatalf("ParseDef: %v", err)
	}
	if d.Name != "quality_gate" || d.EntryName != "Quality Gate" || d.Timeout != DefaultTimeout || !d.ExposeAsTool || len(d.Steps) != 1 {
		t.Fatalf("def = %#v", d)
	}

	d, err = ParseDef(base(map[string]string{
		"timeout":        "90s",
		"expose_as_tool": "false",
		"params":         `[{"name":"root_path","description":"root","required":true},{"name":"paths","description":"files"}]`,
	}))
	if err != nil {
		t.Fatalf("ParseDef: %v", err)
	}
	if d.Timeout != 90*time.Second || d.ExposeAsTool || len(d.Params) != 2 {
		t.Fatalf("def = %#v", d)
	}
	if got := d.Signature(); got != "quality_gate(root_path, paths?)" {
		t.Fatalf("Signature = %q", got)
	}

	for _, bad := range []map[string]string{
		{"timeout": "-1s"},
		{"params": "nope"},
		{"expose_as_tool": "maybe"},
		{"steps": `[{"id":"a"}]`},
	} {
		if _, err := ParseDef(base(bad)); err == nil {
			t.Errorf("expected error for %v", bad)
		}
	}

	if IsRunnable(entry.Entry{Kind: "workflow", Name: "prose", Body: "just text"}) {
		t.Fatal("prose workflow reported runnable")
	}
	if IsRunnable(entry.Entry{Kind: "tool", Name: "x", Fields: map[string]string{"steps": "[]"}}) {
		t.Fatal("non-workflow reported runnable")
	}
}
