package main

import (
	"testing"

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
