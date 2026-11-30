package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madicen/naitv-mcp/internal/store"
	"github.com/madicen/naitv-mcp/pkg/entry"
)

func seedWorkflowDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	for _, e := range []entry.Entry{
		{
			Kind: "tool", Name: "check",
			// Reports a finding only when mode=bad; echoes the mode into context.
			Fields: map[string]string{"io_mode": "json", "exec": `if grep -q '"mode":"bad"'; then ` +
				`echo '{"findings":[{"path":"x.go","line":1,"rule":"R","severity":"error","message":"broken","fix_hint":"fix it"}]}'; ` +
				`else echo '{"findings":[]}'; fi`},
		},
		{
			Kind: "tool", Name: "ctx",
			Fields: map[string]string{"io_mode": "json", "exec": `cat >/dev/null; echo '{"context":"hi"}'`},
		},
		{
			Kind: "workflow", Name: "gate", Body: "Gate.",
			Fields: map[string]string{
				"params": `[{"name":"mode","description":"good or bad","required":true}]`,
				"steps":  `[{"id":"check","tool":"check","args":{"mode":"{mode}"}},{"id":"ctx","tool":"ctx","when":"failed"}]`,
			},
		},
	} {
		if _, err := st.Create(e); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}
	return dbPath
}

func TestRunWorkflowCLI(t *testing.T) {
	dbPath := seedWorkflowDB(t)
	ctx := context.Background()

	cases := []struct {
		name     string
		kv       []string
		argsJSON string
		format   string
		wantCode int
		wantOut  string
		wantErr  string
	}{
		{name: "ok report", kv: []string{"mode=good"}, format: "report", wantCode: 0, wantOut: "All checks passed."},
		{name: "findings report", argsJSON: `{"mode":"bad"}`, format: "report", wantCode: 1, wantOut: "1. x.go:1 [R] broken — FIX: fix it"},
		{name: "--arg overrides --args-json", kv: []string{"mode=good"}, argsJSON: `{"mode":"bad"}`, format: "json", wantCode: 0, wantOut: `"ok": true`},
		{name: "missing required", format: "report", wantCode: 2, wantErr: "missing required param(s): mode"},
		{name: "bad arg", kv: []string{"novalue"}, format: "report", wantCode: 2, wantErr: "want key=value"},
		{name: "bad format", format: "xml", wantCode: 2, wantErr: "--format"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := runWorkflow(ctx, dbPath, "gate", tc.kv, tc.argsJSON, tc.format, &out, &errOut)
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d; stdout=%q stderr=%q", code, tc.wantCode, out.String(), errOut.String())
			}
			if tc.wantOut != "" && !strings.Contains(out.String(), tc.wantOut) {
				t.Fatalf("stdout = %q, want %q", out.String(), tc.wantOut)
			}
			if tc.wantErr != "" && !strings.Contains(errOut.String(), tc.wantErr) {
				t.Fatalf("stderr = %q, want %q", errOut.String(), tc.wantErr)
			}
		})
	}

	var out, errOut bytes.Buffer
	if code := runWorkflow(ctx, dbPath, "nope", nil, "", "report", &out, &errOut); code != 2 {
		t.Fatalf("unknown workflow code = %d", code)
	}

	out.Reset()
	if code := runWorkflow(ctx, dbPath, "gate", []string{"mode=bad"}, "", "json", &out, &errOut); code != 1 {
		t.Fatalf("json findings code = %d", code)
	}
	var res map[string]any
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("json output: %v\n%s", err, out.String())
	}
	if steps, _ := res["steps"].([]any); len(steps) != 2 || steps[1].(map[string]any)["skipped"] != false {
		t.Fatalf("expected when=failed ctx step to run: %v", res["steps"])
	}
}

func TestListWorkflowsCLI(t *testing.T) {
	dbPath := seedWorkflowDB(t)
	var out bytes.Buffer
	if err := listWorkflows(dbPath, &out); err != nil {
		t.Fatalf("listWorkflows: %v", err)
	}
	if !strings.Contains(out.String(), "gate\tgate(mode)") {
		t.Fatalf("list output = %q", out.String())
	}
}
