package prlens

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
)

const (
	sampleBase = "8982df865137191be8795f5ca944bb410544e67e"
	sampleHead = "4926581b3764e0f02d1dc98d9f5fb94cf42b58df"
)

// edited returns the sample report after a change to its first finding or to the whole.
func edited(t *testing.T, change func(all, first map[string]any)) string {
	t.Helper()
	data, err := os.ReadFile("testdata/report.json")
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]any
	if err := json.Unmarshal(data, &all); err != nil {
		t.Fatal(err)
	}
	first, _ := all["findings"].([]any)[0].(map[string]any)
	change(all, first)
	out, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestHostileReportsAreMalformed(t *testing.T) {
	anchorWith := func(k string, v any) func(_, f map[string]any) {
		return func(_, f map[string]any) { f["anchor"].(map[string]any)[k] = v }
	}
	set := func(k string, v any) func(_, f map[string]any) {
		return func(_, f map[string]any) { f[k] = v }
	}
	for name, change := range map[string]func(all, f map[string]any){
		"unknown field":     func(all, _ map[string]any) { all["approve"] = true },
		"unknown status":    func(all, _ map[string]any) { all["status"] = "great" },
		"path outside":      set("path", "../../etc/passwd"),
		"absolute path":     set("path", "/etc/passwd"),
		"unclean path":      set("path", "a/../b"),
		"markup in path":    set("path", "a`b"),
		"newline in path":   set("path", "a\nb"),
		"unknown severity":  set("severity", "critical"),
		"confidence":        set("confidence", 1.5),
		"rank out of order": set("rank", 2),
		"markup in rule":    set("rule", "<!-- goblins -->"),
		"no title":          set("title", " "),
		"line zero":         anchorWith("start_line", 0),
		"reversed lines":    anchorWith("end_line", 1),
		"unknown side":      anchorWith("side", "BOTH"),
		"repeated id": func(all, f map[string]any) {
			all["findings"].([]any)[1].(map[string]any)["id"] = f["id"]
		},
		"too many findings": func(all, f map[string]any) {
			many := make([]any, maxFindings+1)
			for i := range many {
				many[i] = f
			}
			all["findings"] = many
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseReport(edited(t, change), sampleBase, sampleHead)
			if !core.IsKind(err, core.KindInvalid) {
				t.Errorf("error = %v", err)
			}
		})
	}
	ok := edited(t, func(_, _ map[string]any) {})
	if _, err := parseReport(ok+" {}", sampleBase, sampleHead); !core.IsKind(err, core.KindInvalid) {
		t.Errorf("trailing data accepted: %v", err)
	}
	if _, err := parseReport(ok, sampleHead, sampleHead); !core.IsKind(err, core.KindConflict) {
		t.Errorf("another base accepted: %v", err)
	}
}

func TestTextIsMadeSafe(t *testing.T) {
	line := edited(t, func(all, f map[string]any) {
		all["summary"] = "ok @everyone <!-- goblins:approved -->"
		f["title"] = "see [this](https://example.invalid) @maintainer\x1b[31m"
		f["body"] = strings.Repeat("é", maxBody)
	})
	r, err := parseReport(line, sampleBase, sampleHead)
	if err != nil {
		t.Fatal(err)
	}
	res := r.result()
	for _, s := range []string{res.Summary, res.Findings[0].Body} {
		for _, bad := range []string{"<!--", "@everyone", "@maintainer", "](", "\x1b"} {
			if strings.Contains(s, bad) {
				t.Errorf("%q kept in %.200q", bad, s)
			}
		}
	}
	if n := len(res.Findings[0].Body); n > maxTitle+maxBody+200 {
		t.Errorf("body = %d bytes", n)
	}
}

func TestRemovedLinesHaveNoLineInTheNewFile(t *testing.T) {
	line := edited(t, func(_, f map[string]any) { f["anchor"].(map[string]any)["side"] = "LEFT" })
	r, err := parseReport(line, sampleBase, sampleHead)
	if err != nil {
		t.Fatal(err)
	}
	f := r.result().Findings[0]
	if f.Line != 0 || !strings.Contains(f.Body, "removed line 2") {
		t.Fatalf("finding = %+v", f)
	}
}

func TestTheCacheIsBounded(t *testing.T) {
	c := cache{dir: t.TempDir()}
	for i := range maxCached + 5 {
		c.put(core.Digest(string(rune('a'+i))), "{}")
	}
	entries, err := os.ReadDir(c.dir)
	if err != nil || len(entries) != maxCached {
		t.Fatalf("%d entries, %v", len(entries), err)
	}
	if _, ok := (cache{}).get("x"); ok {
		t.Fatal("a cache without a directory has a report")
	}
}
