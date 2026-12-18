package web

import (
	"context"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/dispatch"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// These are the records of the approvals of the merge of task 17 in the tests of the panel.
const (
	// mergeWait17 is the reason task 17 waits for the approval of the merge, and mergeQuestion17
	// what the owner is asked there.
	mergeWait17     = "допуск к мержу выполнен: PR #17 на " + head
	mergeQuestion17 = "Выполнить мерж PR #17 с HEAD " + head + " в develop?"
	// mergeLink17 is the discussion of the pull request where the owner answers, and
	// mergeRefused17 the comment where the owner refused.
	mergeLink17    = "https://github.com/example/tp/pull/17"
	mergeRefused17 = mergeLink17 + "#issuecomment-31"
)

// approvalStore fills the database as fixedStore does and makes task 17 wait for the approval of
// the merge of the kind — the merge of the pull request or the changes of its gates: the stage of
// the wait with its reason and the open notice about the pull request. It returns the store with
// the path of its database.
func approvalStore(t *testing.T, kind string) (*store.Store, string) {
	t.Helper()
	st, path := fixedStore(t)
	ctx := context.Background()
	if _, _, err := st.WaitForDecision(ctx, store.Notice{RepoID: "R", AttemptID: 3, Kind: kind, Object: "PR #17",
		Version: head, Reason: mergeWait17, Question: mergeQuestion17, Options: []store.Option{
			{Action: "approve", Title: "Слить PR"}, {Action: "reject", Title: "Не сливать"}}, Number: 17,
		Discussion: mergeLink17, PolicyVersion: "policy-1"}); err != nil {
		t.Fatalf("WaitForDecision(17, %s) error = %v", kind, err)
	}
	if _, err := st.SetStage(ctx, 3, store.StageNeedsHuman, mergeWait17, head, 0, ""); err != nil {
		t.Fatalf("SetStage(needs-human) error = %v", err)
	}
	return st, path
}

// TestCardShowsTheWaitForAnApprovalOfTheMergeAndWhoEndedIt covers the card of the task that
// waits for an approval of the merge — of the pull request by human.pr or of the changes of its
// gates by human.protected —, and for a hold of the admission that asks the owner — the working
// branch moved (base-moved) or the body of the issue changed (criteria-edited): the question
// names the kind, the commit and the discussion of the pull request where the owner answers, and
// the source of the resolution is the wait with the link to that discussion. An attempt that
// ended without success names the owner and the refusal when the refusal of such an approval or
// of such a hold ended it; when the approval stood and the coordinator ended the attempt by a
// flag of the policy, the panel names that flag — human.protected — and not the exception.
func TestCardShowsTheWaitForAnApprovalOfTheMergeAndWhoEndedIt(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{dispatch.PRKind, dispatch.ProtectedKind, dispatch.BaseMovedKind,
		dispatch.CriteriaEditedKind} {
		st, path := approvalStore(t, kind)
		waiting, err := readerOf(path).Card(ctx, 3)
		if err != nil || waiting.Stage != store.StageNeedsHuman || waiting.Question == nil || waiting.Question.Kind != kind ||
			waiting.Question.Discussion != mergeLink17 || waiting.Question.Version != head || waiting.Resolution == nil ||
			waiting.Resolution.Source != "ожидание решения владельца: обращение #1, политика policy-1" ||
			waiting.Resolution.Link != mergeLink17 {
			t.Errorf("Card(17) в ожидании одобрения %s = %+v, %v; want вопрос вида %s со ссылкой на обсуждение PR и источником ожидания",
				kind, waiting, err, kind)
		}
		if _, err := st.ResolveNotice(ctx, 1, store.Answer{Action: "reject", Author: "MinistrBob", CommentID: "IC_31",
			CommentURL: mergeRefused17, At: due}); err != nil {
			t.Fatalf("ResolveNotice(17, %s) error = %v", kind, err)
		}
		if _, err := st.SetStage(ctx, 3, store.StageUnsuccessful, mergeWait17+"; прекращено по решению MinistrBob ("+
			mergeRefused17+")", head, 0, ""); err != nil {
			t.Fatalf("SetStage(unsuccessful) error = %v", err)
		}
		ended, err := readerOf(path).Card(ctx, 3)
		if err != nil || ended.Question != nil || ended.Resolution == nil ||
			ended.Resolution.Source != "решение владельца MinistrBob: reject" || ended.Resolution.Link != mergeRefused17 {
			t.Errorf("Card(17) после отказа в одобрении %s = вопрос %+v, разрешение %+v, %v; want отказ владельца со ссылкой на комментарий",
				kind, ended.Question, ended.Resolution, err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	}
	st, path := approvalStore(t, dispatch.PRKind)
	if _, err := st.ResolveNotice(ctx, 1, store.Answer{Action: "approve", Author: "MinistrBob", CommentID: "IC_32",
		CommentURL: mergeLink17 + "#issuecomment-32", At: due}); err != nil {
		t.Fatalf("ResolveNotice(17, approve) error = %v", err)
	}
	const refused = "изменение гейтов отклонено КМ: операция не перечислена в политике (human.protected = false): Makefile; " +
		"решение КМ: human.protected = false (политика policy-2)"
	if _, err := st.SetStage(ctx, 3, store.StageUnsuccessful, refused, head, 0, ""); err != nil {
		t.Fatalf("SetStage(unsuccessful) error = %v", err)
	}
	ended, err := readerOf(path).Card(ctx, 3)
	if err != nil || ended.Resolution == nil ||
		ended.Resolution.Source != "решение КМ по правилу human.protected = false политики ТП" ||
		ended.Resolution.Link != "https://github.com/example/tp/issues/17" {
		t.Errorf("Card(17) после решения КМ по human.protected = разрешение %+v, %v; want источник — правило human.protected = false со ссылкой на issue",
			ended.Resolution, err)
	}
}
