package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"--help"}, {"-h"}} {
		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)
		if code != 0 || !strings.Contains(stdout.String(), "kilo-man [--help]") || stderr.Len() != 0 {
			t.Errorf("run(%q) = %d, stdout = %q, stderr = %q", args, code, stdout.String(), stderr.String())
		}
	}
}

func TestUnknownArgument(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"unknown"}, &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "--help") {
		t.Errorf("run with unknown argument = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}

func TestCheckSpec(t *testing.T) {
	t.Setenv("GIT_ALLOW_PROTOCOL", "")
	repo := t.TempDir()
	const path = "docs/spec [v1].md"
	const spec = "# ТЗ первой версии\n\nПроверяем принятую редакцию.\n"
	// Неизменённый шаблон dev-pipeline из карты компонента CLI.
	const template = `# ТЗ первой версии

<!-- Черновик заполняют владелец ТП и architect. Согласованные ответы и открытые
вопросы сохраняют здесь между сессиями. После принятия первой версии новые
требования оформляют в docs/changes/NNN-*.md. -->

## Для кого и какую задачу решаем

## Что входит в первую версию

## Термины

<!-- Раздел можно опустить. Для неоднозначного термина запиши согласованное
значение и пример, на котором разные трактовки дали бы разное поведение. -->

## Пользовательские сценарии и критерии приёмки

## Ограничения, ошибки и граничные случаи

## Что отложено

## Открытые вопросы
`
	gitFixture(t, repo, "init", "--quiet", "--template=")
	if err := os.Mkdir(filepath.Join(repo, "docs"), 0755); err != nil {
		t.Fatal(err)
	}
	writeSpec := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, path), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		t.Helper()
		gitFixture(t, repo, "add", "--all")
		gitFixture(t, repo, "commit", "--quiet", "-m", message)
		return gitFixture(t, repo, "rev-parse", "HEAD")
	}

	writeSpec(spec)
	accepted := commit("accepted spec")
	blob := gitFixture(t, repo, "rev-parse", accepted+":"+path)
	if err := os.WriteFile(filepath.Join(repo, "docs", "notes.md"), []byte("Соседний файл\n"), 0644); err != nil {
		t.Fatal(err)
	}
	neighbor := commit("add neighboring file")
	gitFixture(t, repo, "branch", "checked-spec", neighbor)
	writeSpec(spec + "\n")
	changed := commit("change spec bytes")
	writeSpec("")
	empty := commit("empty spec")
	writeSpec(template)
	placeholder := commit("untouched template")
	writeSpec(template + "\nОтложены уведомления.\n")
	filled := commit("filled template")
	filledBlob := gitFixture(t, repo, "rev-parse", filled+":"+path)
	if err := os.Remove(filepath.Join(repo, path)); err != nil {
		t.Fatal(err)
	}
	missing := commit("remove spec")
	writeSpec("Незакоммиченный текст\n")

	for _, tc := range []struct {
		name, ref, accepted, checked, contentID, reason string
	}{
		{name: "same commit", ref: accepted, accepted: accepted, checked: accepted, contentID: blob},
		{name: "neighbor changed", ref: "checked-spec", accepted: accepted, checked: neighbor, contentID: blob},
		{name: "filled template", ref: filled, accepted: filled, checked: filled, contentID: filledBlob},
		{name: "file missing", ref: missing, accepted: accepted, reason: "файл отсутствует"},
		{name: "empty file", ref: empty, accepted: accepted, reason: "файл пуст"},
		{name: "unfilled template", ref: placeholder, accepted: placeholder, reason: "незаполненный шаблон"},
		{name: "spec changed", ref: changed, accepted: accepted, reason: "редакции не совпадают"},
		{name: "accepted file missing", ref: accepted, accepted: missing, reason: "файл отсутствует"},
		{name: "unknown ref", ref: "unknown-ref", accepted: accepted, reason: "не удалось разрешить проверяемую ссылку"},
		{name: "accepted ref instead of SHA", ref: accepted, accepted: "checked-spec", reason: "полный SHA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"check-spec", "--repo", repo, "--path", path, "--ref", tc.ref, "--accepted", tc.accepted}
			var stdout, stderr bytes.Buffer
			code := run(args, &stdout, &stderr)
			if tc.reason != "" {
				if code == 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), path) || !strings.Contains(stderr.String(), tc.reason) {
					t.Fatalf("code = %d, stdout = %q, stderr = %q; want failure with %q and %q", code, stdout.String(), stderr.String(), path, tc.reason)
				}
				return
			}
			if code != 0 || stderr.Len() != 0 {
				t.Fatalf("code = %d, stderr = %q; want success", code, stderr.String())
			}
			var result map[string]string
			if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
				t.Fatalf("invalid result %q: %v", stdout.String(), err)
			}
			want := map[string]string{"path": path, "checked_sha": tc.checked, "accepted_sha": tc.accepted, "content_id": tc.contentID}
			if !maps.Equal(result, want) {
				t.Errorf("result = %v; want %v", result, want)
			}
		})
	}
}

func gitFixture(t *testing.T, repo string, args ...string) string {
	t.Helper()
	config := []string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgSign=false", "-c", "core.autocrlf=false"}
	cmd := exec.Command("git", append(config, args...)...)
	cmd.Dir = repo
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}
