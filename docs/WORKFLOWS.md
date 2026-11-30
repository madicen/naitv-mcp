# Runnable workflows

A plain `kind=workflow` entry is prose: it is rendered into the init bundle and
the model decides whether to follow it. A **runnable workflow** adds a `steps`
field. The server itself then runs the listed executable tools in order and
returns **one** compact report, so even a weak local model only has to make a
single tool call and read the result. Hooks and editors can run the same workflow
from the CLI without any model.

## Entry fields

| Field | Required | Meaning |
|-------|----------|---------|
| `steps` | yes | JSON array of step objects (see below). Non-empty; step ids must be unique. |
| `params` | no | JSON array of `{name,description,required}`, same format as tools. Required params are enforced. |
| `timeout` | no | Total budget for the whole run (Go duration, default `10m`). |
| `expose_as_tool` | no | `true` (default) registers the workflow as its own MCP tool; `false` makes it reachable only via `run_workflow`. |

Entry `name` → tool name (sanitised, e.g. `quality-gate` → `quality_gate`).
Entry `body` → tool description; its first line is used in the init bundle.

## Step schema

```json
{
  "id": "lint",                  // required, unique within the workflow
  "tool": "go-lint",             // required, name of an executable tool entry
  "args": {"root_path": "{root_path}", "paths": "{paths}"},  // optional
  "when": "always",              // always | ok | failed   (default always)
  "on_fail": "continue",         // continue | stop        (default continue)
  "timeout": "2m",               // optional per-step override of the tool timeout
  "optional": false              // skip with a note if the tool is not installed/active/enabled
}
```

- **tool** is matched against active executable tools by sanitised name, at run
  time, so a workflow may use tools from another plugin.
- **args** omitted → the workflow's arguments are passed through unchanged.
  JSON-mode tools receive the object on stdin; text-mode tools get string
  `{param}` interpolation (non-strings are JSON-encoded).
- **when** is evaluated against the aggregate so far: the run is *failed* once a
  non-optional step has errored or any step has reported an `error`/`warning`
  finding. `when: "failed"` is useful for "gather more context only if
  something broke" steps.
- **on_fail: stop** skips all later steps when this step is not ok (execution
  error, or it reported `error`/`warning` findings).

### Placeholders

Substitution works on decoded JSON values, never by splicing raw JSON text.

| Form | Resolves to |
|------|-------------|
| `{param}` | A workflow argument. `{opts.strict}` walks into objects. |
| `{steps.<id>}` | The whole parsed output of an earlier step. |
| `{steps.<id>.<path>}` | A dotted path into that output; numeric segments index arrays (`{steps.scan.files.0}`). |

- A string that is **exactly** one placeholder (`"{paths}"`) is replaced by the
  raw value of any JSON type (array, object, number…). If it cannot be resolved
  the key (or array element) is dropped, so tools see a missing argument rather
  than a literal `{paths}`.
- Placeholders **embedded** in a longer string (`"--root={root_path}"`) are
  string-substituted: strings verbatim, `null` as empty, other values
  JSON-encoded; unresolved placeholders become empty.
- Step references must point at an earlier step (checked at install/parse time).

## Step output contract

JSON-mode tools (and text tools whose stdout happens to be JSON) may return:

```json
{
  "findings": [
    {"path": "main.go", "line": 12, "rule": "unused", "severity": "error",
     "message": "x declared and not used", "fix_hint": "remove x or use it"}
  ],
  "context": "free-form text worth showing the model"
}
```

- Findings are collected across steps, tagged with `source` (the step tool),
  de-duplicated by `(path, line, rule)` (first one wins) and sorted by path, line.
- Severities are lower-cased; `warn` → `warning`; a missing severity counts as
  `warning`. Only `error` and `warning` fail the run (`info`, `hint`, … do not).
- A non-zero exit that is explained by blocking findings is **not** an execution
  error (many linters exit 1 when they report issues). Any other non-zero exit,
  spawn failure, timeout or invalid JSON is a step error.

## Result

```json
{
  "workflow": "quality-gate",
  "ok": false,
  "summary": "quality-gate failed: 2 step(s) ran; 1 finding(s) (1 error, 0 warning) in 1 file(s)",
  "findings": [{"path":"main.go","line":12,"rule":"unused","severity":"error","message":"…","fix_hint":"…","source":"go-lint"}],
  "contexts": [{"source": "symbol-map", "context": "…"}],
  "steps": [{"id":"lint","tool":"go-lint","ok":false,"exit_code":0,"duration_ms":812,"skipped":false,"output":{…}},
            {"id":"opt","tool":"staticcheck","ok":true,"exit_code":0,"duration_ms":0,"skipped":true,"note":"optional tool \"staticcheck\" not installed or not active"}],
  "report": "Fix these 1 issue(s), in order:\n1. main.go:12 [unused] x declared and not used — FIX: remove x or use it"
}
```

`ok` is true when no non-optional step errored and no `error`/`warning` findings
were reported. `report` is terse markdown for weak models:

- `All checks passed.` when ok; otherwise
- a numbered fix list grouped by file, `path:line [rule] message — FIX: fix_hint`,
  capped at 40 items with a `(N more)` line,
- `Failed steps:` for step errors,
- then any collected `Context:` blocks.

## Running a workflow

**MCP**

- Each runnable workflow with `expose_as_tool=true` is its own tool, e.g.
  `quality_gate(root_path, paths)`. It hot-reloads like other dynamic tools. If
  the name collides with an executable tool or a built-in tool, the tool wins and
  a warning is logged; use `run_workflow` instead.
- `run_workflow(name, args)` runs any runnable workflow by entry or tool name.
- `list_workflows` lists runnable workflows with their params and steps.

Both return the result JSON as text. Findings are **not** MCP errors
(`isError=false`); `isError` is only set for runner failures (unknown workflow,
missing required params).

**CLI** (git hooks, editor tasks, agent hooks)

```bash
naitv-mcp workflow list
naitv-mcp workflow run quality-gate --arg root_path=. --arg paths=main.go
naitv-mcp workflow run quality-gate --args-json '{"root_path":".","paths":["a.go","b.go"]}' --format json
```

`--args-json` is applied first, then each `--arg key=value` (string values).
`--format report` (default) prints the report; `--format json` prints the full
result. Exit codes: `0` ok, `1` findings or failed steps, `2` runner error.

Example `.git/hooks/pre-commit`:

```sh
#!/bin/sh
exec naitv-mcp workflow run quality-gate --arg root_path="$(git rev-parse --show-toplevel)"
```

## Init bundle

Runnable workflows render as a single call instruction instead of their steps:

```
### quality-gate

Runnable workflow: call `quality_gate`(root_path, paths) — Run build, vet and lint on changed files.
```

## Plugin example

```json
{
  "kind": "workflow",
  "name": "quality-gate",
  "body": "Run build, vet and lint on changed files. Call after every edit.",
  "fields": {
    "params": "[{\"name\":\"root_path\",\"description\":\"Project root\",\"required\":true},{\"name\":\"paths\",\"description\":\"Changed files\"}]",
    "timeout": "5m",
    "steps": "[{\"id\":\"build\",\"tool\":\"go-build\",\"args\":{\"root_path\":\"{root_path}\"},\"on_fail\":\"stop\"},{\"id\":\"vet\",\"tool\":\"go-vet\",\"args\":{\"root_path\":\"{root_path}\"}},{\"id\":\"lint\",\"tool\":\"golangci-lint\",\"args\":{\"root_path\":\"{root_path}\",\"paths\":\"{paths}\"},\"optional\":true},{\"id\":\"explain\",\"tool\":\"symbol-context\",\"args\":{\"root_path\":\"{root_path}\",\"findings\":\"{steps.vet.findings}\"},\"when\":\"failed\",\"optional\":true}]"
  }
}
```

`install_plugin` rejects a workflow whose `steps` do not parse (bad JSON,
duplicate or missing ids, invalid `when`/`on_fail`/`timeout`, references to
later steps). Steps that use tools neither in the plugin nor already installed
are accepted but listed as warnings in the install result.
