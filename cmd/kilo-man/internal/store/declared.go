package store

import (
	"regexp"
	"strings"
)

// affectsHeading is the heading of the section of the body of an issue where the plan names
// the paths and the shared resources the task touches: the heading of level two by that name.
var affectsHeading = regexp.MustCompile(`^##[ \t]+Затрагивает[ \t]*$`)

// anyHeading is a line that opens a section of the body.
var anyHeading = regexp.MustCompile(`^#`)

// marker is the bullet or the number a line of a list begins with.
var marker = regexp.MustCompile(`^(?:[-*+]|[0-9]+[.)])[ \t]+`)

// quoted is a path in backticks; bare is a name outside the backticks — letters, digits,
// underscore, dot, slash and hyphen — as far as it goes.
var (
	quoted = regexp.MustCompile("`([^`]+)`")
	bare   = regexp.MustCompile(`[\p{L}\p{N}_][\p{L}\p{N}_./-]*`)
)

// connectors join the items of a line and name nothing.
var connectors = map[string]bool{"и": true, "или": true, "либо": true}

// Declared returns the paths and the shared resources the body of an issue declares in its
// section "Затрагивает" — from the heading of level two by that name up to the next heading.
// A line of the section lists its items by commas or by the connectors и, или and либо, with
// or without a bullet: a path in backticks — a file, or a directory with or without the
// closing slash — and a bare name of a shared resource, as стенд. The keys are normalized —
// no closing slash and no punctuation of the sentence —, deduplicated and in the order of the
// section. A body without the section declares nothing.
func Declared(body string) []string {
	var keys []string
	inside := false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if anyHeading.MatchString(line) {
			inside = affectsHeading.MatchString(line)
			continue
		}
		if !inside || line == "" {
			continue
		}
		keys = append(keys, items(line)...)
	}
	return dedupe(keys)
}

// Crosses reports whether two declared keys intersect: the same path or resource, or a file or
// a subdirectory inside the directory the other names. The declared directory docs and the file
// docs/deploy.md cross; docs and design do not, nor do queue and cmd/kilo-man/internal/queue.
func Crosses(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// items returns the keys one line of the section declares: the paths in backticks, then the
// bare names.
func items(line string) []string {
	line = marker.ReplaceAllString(strings.TrimSpace(line), "")
	var keys []string
	for _, match := range quoted.FindAllStringSubmatch(line, -1) {
		if key := normalize(strings.TrimSpace(match[1])); key != "" {
			keys = append(keys, key)
		}
	}
	for _, name := range bare.FindAllString(quoted.ReplaceAllString(line, " "), -1) {
		if connectors[name] {
			continue
		}
		if key := normalize(name); key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

// normalize strips what is no part of a key: the slashes around it, the dot of the current
// directory before it and the punctuation of the sentence after it.
func normalize(key string) string {
	key = strings.Trim(strings.TrimSpace(key), "/")
	key = strings.TrimRight(key, ".,;:")
	for strings.HasPrefix(key, "./") {
		key = strings.TrimPrefix(key, "./")
	}
	return key
}

// dedupe removes the keys that came before, keeping the order.
func dedupe(keys []string) []string {
	seen := make(map[string]bool, len(keys))
	unique := keys[:0]
	for _, key := range keys {
		if seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, key)
	}
	return unique
}
