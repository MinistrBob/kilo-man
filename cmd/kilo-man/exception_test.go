package main

import (
	"os"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
)

// TestExceptionOfThePolicy covers what the commands of the dispatcher take from the policy of the
// registered project for an exception of the task, for the approvals of the merge and for the
// closing of the issue: the flags human.exception, human.pr, human.protected and human.close_issue
// as the policy names them — and on when the policy omits them —, the changes of the gates the
// policy lists, the version of the policy and the accounts that decide. An installation without
// a policy gets nothing: there the attempt goes to the human as in M1, the merge waits for no
// approval and the operator closes the issue.
func TestExceptionOfThePolicy(t *testing.T) {
	if got := exceptionOf(nil); got != nil {
		t.Errorf("exceptionOf(nil) = %+v; want nil: установка без политики", got)
	}
	if got := gateRuleOf(nil); got != nil {
		t.Errorf("gateRuleOf(nil) = %+v; want nil: установка без политики", got)
	}
	omitted := policy.Policy{Version: "version-1", Owner: "MinistrBob"}
	if got := exceptionOf(&omitted); got == nil || !got.Human || got.Version != "version-1" ||
		!got.Deciders.Decides("MinistrBob") || got.Deciders.Decides("stranger") {
		t.Errorf("exceptionOf() без ключа = %+v; want ожидание человека, версия политики и решающий владелец", got)
	}
	// Опущенные human.pr, human.protected и human.close_issue ждут владельца: мерж, изменение
	// гейтов и закрытие issue — не КМ.
	if got := exceptionOf(&omitted); got.AutoMerge || got.AutoGates || got.AutoClose || got.AutoUpdate || len(got.Gates) != 0 {
		t.Errorf("exceptionOf() без ключа = %+v; want ожидание одобрения мержа и гейтов и закрытия человеком, вопрос об "+
			"обновлении ветки, без списка", got)
	}
	off := policy.Policy{Version: "version-2", Human: map[string]bool{policy.FlagException: false, policy.FlagPR: false,
		policy.FlagProtected: false, policy.FlagCloseIssue: false}, Gates: []string{"Makefile", "docs/design"}}
	if got := exceptionOf(&off); got == nil || got.Human || got.Version != "version-2" || !got.AutoMerge || !got.AutoGates ||
		!got.AutoClose || got.AutoUpdate || len(got.Gates) != 2 || got.Gates[1] != "docs/design" {
		t.Errorf("exceptionOf() с выключенными exception, pr, protected и close_issue = %+v; want решение КМ по правилу "+
			"со списком гейтов и закрытием issue КМ, обновление ветки — по вопросу", got)
	}
	// agent.branch_autoupdate = true: ушедшая база обновляется КМ без вопроса.
	auto := policy.Policy{Version: "version-3", Agent: map[string]bool{policy.FlagBranchAutoupdate: true}}
	if got := exceptionOf(&auto); got == nil || !got.AutoUpdate {
		t.Errorf("exceptionOf() с agent.branch_autoupdate = true = %+v; want обновление ветки КМ", got)
	}
	if got := gateRuleOf(&off); got == nil || !got.Auto || len(got.Allowed) != 2 || got.Version != "version-2" {
		t.Errorf("gateRuleOf() с human.protected = false = %+v; want правило по списку с версией политики", got)
	}
	if got := gateRuleOf(&omitted); got == nil || got.Auto || len(got.Allowed) != 0 || got.Version != "version-1" {
		t.Errorf("gateRuleOf() без ключа = %+v; want решение владельца без списка", got)
	}
	if retryPause <= 0 {
		t.Errorf("пауза повтора = %s; want положительная: до срока шаг не спрашивает GitHub", retryPause)
	}
}

// TestTheRuleNamesTheFileTheFlagComesFromAsThePolicyReadIt covers change 003, section 7.6, over
// real files: the rule the commands take from the policy knows where the effective value of each
// flag of the human comes from, as policy.Load read it. A flag the file of the defaults of the
// installation turns off is named with that file and its version — the SHA-256 of its bytes —;
// a flag the policy of the project turns off keeps the policy by its version; a flag nobody
// turns off is on and built into the program. The text of the decision of the coordinator names
// the file so.
func TestTheRuleNamesTheFileTheFlagComesFromAsThePolicyReadIt(t *testing.T) {
	const defaults = `{"human": {"exception": false}}`
	root := t.TempDir()
	db, _, policyPath := registeredProject(t, root, withPolicy(`"reviewer": "reviewer-bot"`,
		`"reviewer": "reviewer-bot", "owner": "MinistrBob", "human": {"pr": false}`))
	if err := os.WriteFile(policy.DefaultsPath(db), []byte(defaults), 0644); err != nil {
		t.Fatal(err)
	}
	loaded, err := policy.Load(db, policyPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.DefaultsVersion != sha256Of(defaults) {
		t.Fatalf("версия файла умолчаний = %q; want %q", loaded.DefaultsVersion, sha256Of(defaults))
	}
	rule := exceptionOf(&loaded)
	if rule.From[dispatch.ExceptionKind] != policy.SourceDefaults || rule.From[dispatch.PRKind] != policy.SourcePolicy ||
		rule.From[dispatch.ProtectedKind] != policy.SourceBuiltIn || rule.From[dispatch.CloseKind] != policy.SourceBuiltIn ||
		rule.DefaultsVersion != sha256Of(defaults) || rule.Human || !rule.AutoMerge {
		t.Fatalf("правило = %+v; want exception из умолчаний, pr из политики, protected и close_issue вшиты, "+
			"с версией умолчаний %q", rule, sha256Of(defaults))
	}
	if got, want := rule.DecidedBy(dispatch.ExceptionKind),
		"; решение КМ: human.exception = false (умолчания "+sha256Of(defaults)+")"; got != want {
		t.Errorf("решение КМ по исключению = %q; want %q", got, want)
	}
	if got, want := rule.DecidedBy(dispatch.PRKind),
		"; решение КМ: human.pr = false (политика "+loaded.Version+")"; got != want {
		t.Errorf("решение КМ по мержу = %q; want %q", got, want)
	}

	// Без файла умолчаний вшитый human.exception включён: правило ждёт человека, и его решение
	// по любому флагу называет политику.
	db, _, policyPath = registeredProject(t, t.TempDir(), withPolicy(`"reviewer": "reviewer-bot"`,
		`"reviewer": "reviewer-bot", "owner": "MinistrBob"`))
	if loaded, err = policy.Load(db, policyPath); err != nil {
		t.Fatalf("Load() без файла умолчаний error = %v", err)
	}
	if rule = exceptionOf(&loaded); !rule.Human || rule.From[dispatch.ExceptionKind] != policy.SourceBuiltIn ||
		rule.DefaultsVersion != sha256Of("{}") {
		t.Fatalf("правило без файла умолчаний = %+v; want ожидание человека по вшитому флагу", rule)
	}
	if got, want := rule.DecidedBy(dispatch.ExceptionKind),
		"; решение КМ: human.exception = false (политика "+loaded.Version+")"; got != want {
		t.Errorf("решение КМ без файла умолчаний = %q; want %q", got, want)
	}
}
