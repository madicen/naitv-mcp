package workflows

import (
	"reflect"
	"testing"
)

func TestSubstitute(t *testing.T) {
	sc := scope{
		args: map[string]any{
			"root_path": "/repo",
			"paths":     []any{"a.go", "b.go"},
			"n":         float64(3),
			"opts":      map[string]any{"strict": true},
			"empty":     nil,
		},
		steps: map[string]any{
			"scan": map[string]any{
				"files":   []any{"x.go", "y.go"},
				"summary": map[string]any{"count": float64(2)},
			},
			"text": "plain output",
		},
	}

	cases := []struct {
		name string
		in   map[string]any
		want map[string]any
	}{
		{
			name: "raw values keep JSON type",
			in:   map[string]any{"root": "{root_path}", "paths": "{paths}", "n": "{n}", "opts": "{opts}"},
			want: map[string]any{"root": "/repo", "paths": []any{"a.go", "b.go"}, "n": float64(3), "opts": map[string]any{"strict": true}},
		},
		{
			name: "embedded placeholders are string-substituted",
			in:   map[string]any{"cmd": "lint {root_path} --n={n} {paths} {opts.strict}"},
			want: map[string]any{"cmd": `lint /repo --n=3 ["a.go","b.go"] true`},
		},
		{
			name: "step references",
			in: map[string]any{
				"files": "{steps.scan.files}",
				"first": "{steps.scan.files.0}",
				"count": "{steps.scan.summary.count}",
				"msg":   "found {steps.scan.summary.count} in {steps.text}",
			},
			want: map[string]any{
				"files": []any{"x.go", "y.go"},
				"first": "x.go",
				"count": float64(2),
				"msg":   "found 2 in plain output",
			},
		},
		{
			name: "unresolved raw placeholders are dropped, embedded become empty",
			in: map[string]any{
				"missing": "{nope}",
				"badref":  "{steps.scan.files.9}",
				"emb":     "x{nope}y",
				"list":    []any{"{root_path}", "{nope}", "lit"},
			},
			want: map[string]any{"emb": "xy", "list": []any{"/repo", "lit"}},
		},
		{
			name: "nested objects, non-strings and non-placeholder braces untouched",
			in: map[string]any{
				"nested": map[string]any{"root": "{root_path}", "k": true, "re": `\d{3}`, "json": "{ }"},
				"num":    float64(1),
				"null":   "{empty}",
			},
			want: map[string]any{
				"nested": map[string]any{"root": "/repo", "k": true, "re": `\d{3}`, "json": "{ }"},
				"num":    float64(1),
				"null":   nil,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sc.substituteArgs(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got  %#v\nwant %#v", got, tc.want)
			}
		})
	}
}
