package store

import (
	"reflect"
	"testing"
)

// affecting builds the body of an issue with the section "Затрагивает" of the lines, between
// two other sections.
func affecting(lines ...string) string {
	return "<!-- kilo-man-plan:M2-64 -->\n\n## Цель\n\nТекст цели.\n\n## Затрагивает\n\n" +
		join(lines) + "\n\n## Связанные задачи\n\n`cmd/kilo-man/internal/notice/` — не здесь.\n"
}

func join(lines []string) string {
	body := ""
	for _, line := range lines {
		body += line + "\n"
	}
	return body
}

func TestDeclaredReadsTheSectionOfThePathsAndTheSharedResources(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{name: "no section", body: "## Цель\n\n- `docs/deploy.md`\n\n## Не входит\n\n- `compose.yml`", want: nil},
		{name: "empty section", body: affecting(), want: nil},
		{name: "the body of the issue 252", want: []string{"cmd/kilo-man/internal/queue", "cmd/kilo-man/internal/github",
			"cmd/kilo-man/internal/store", "cmd/kilo-man/internal/dispatch", "docs/roadmap.md", "стенд"},
			body: affecting("`cmd/kilo-man/internal/queue/`, `cmd/kilo-man/internal/github/`, `cmd/kilo-man/internal/store/`, " +
				"`cmd/kilo-man/internal/dispatch/`, `docs/roadmap.md`, стенд.")},
		{name: "the body of the issue 66: a list", want: []string{"docs/deploy.md", "compose.yml", "стенд"},
			body: affecting("- `docs/deploy.md`", "- `compose.yml`", "- `стенд`")},
		{name: "a shared resource in parentheses", want: []string{"cmd/kilo-man/main.go", "compose.yml", "стенд"},
			body: affecting("- `cmd/kilo-man/main.go`", "- `compose.yml` (стенд)")},
		{name: "connectors and bullets name nothing", want: []string{"a/b.go", "c", "стенд"},
			body: affecting("* `a/b.go` или `c/` и стенд", "1. `a/b.go`")},
		{name: "normalized", want: []string{"a/b", "c", "d.txt", "стенд"},
			body: affecting("- `/a/b/`", "- `././c/`", "- d.txt.", "- стенд,")},
		{name: "a file is no directory of its neighbour", want: []string{"docs/deploy.md", "docs/design"},
			body: affecting("`docs/deploy.md`, `docs/design`")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Declared(tc.body); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Declared() = %q; want %q", got, tc.want)
			}
		})
	}
}

func TestCrossesTellsAFileInsideADeclaredDirectoryFromANamesake(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{a: "docs", b: "docs", want: true},
		{a: "docs", b: "docs/deploy.md", want: true},
		{a: "docs/deploy.md", b: "docs", want: true},
		{a: "cmd/kilo-man/internal/queue", b: "cmd/kilo-man/internal/queue/poll.go", want: true},
		{a: "docs/deploy.md", b: "docs/design", want: false},
		{a: "docs", b: "design", want: false},
		{a: "queue", b: "cmd/kilo-man/internal/queue", want: false},
		{a: "a/b", b: "a/bc", want: false},
		{a: "стенд", b: "стенд", want: true},
		{a: "Стенд", b: "стенд", want: false},
	} {
		if got := Crosses(tc.a, tc.b); got != tc.want {
			t.Errorf("Crosses(%q, %q) = %t; want %t", tc.a, tc.b, got, tc.want)
		}
	}
}
