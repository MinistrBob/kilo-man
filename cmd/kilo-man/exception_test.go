package main

import (
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
)

// TestExceptionOfThePolicy covers what the commands of the dispatcher take from the policy of the
// registered project for an exception of the task: the flag human.exception as the policy names
// it — and on when the policy omits it —, the version of the policy and the accounts that
// decide. An installation without a policy gets nothing: there the attempt goes to the human as
// in M1.
func TestExceptionOfThePolicy(t *testing.T) {
	if got := exceptionOf(nil); got != nil {
		t.Errorf("exceptionOf(nil) = %+v; want nil: установка без политики", got)
	}
	omitted := policy.Policy{Version: "version-1", Owner: "MinistrBob"}
	if got := exceptionOf(&omitted); got == nil || !got.Human || got.Version != "version-1" ||
		!got.Deciders.Decides("MinistrBob") || got.Deciders.Decides("stranger") {
		t.Errorf("exceptionOf() без ключа = %+v; want ожидание человека, версия политики и решающий владелец", got)
	}
	off := policy.Policy{Version: "version-2", Human: map[string]bool{policy.FlagException: false}}
	if got := exceptionOf(&off); got == nil || got.Human || got.Version != "version-2" {
		t.Errorf("exceptionOf() с human.exception = false = %+v; want решение КМ по правилу", got)
	}
	if retryPause <= 0 {
		t.Errorf("пауза повтора = %s; want положительная: до срока шаг не спрашивает GitHub", retryPause)
	}
}
