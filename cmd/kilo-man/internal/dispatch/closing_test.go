package dispatch

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// coordinator is the account the coordinator writes to GitHub under: the owner of the project,
// whose token the roles work with.
const coordinator = "MinistrBob"

// closeAsk is one request to close the issue of the task the dispatcher sent to GitHub.
type closeAsk struct {
	repo   string
	number int
}

// closed makes GitHub show the issue of the task closed by the account at the moment: the
// state closed with the reason, and the event of the closing at the end of the history.
func (f *fakeGitHub) closed(actor, reason string, at time.Time) {
	f.issue.State, f.issue.StateReason = github.IssueStateClosed, reason
	f.events = append(f.events, github.Event{ID: fmt.Sprintf("CE_%d", len(f.events)+1), Kind: github.EventClosed,
		Actor: actor, At: at})
}

// reopened makes GitHub show the issue of the task opened again by the account at the moment:
// the state open, and the event of the reopening at the end of the history.
func (f *fakeGitHub) reopened(actor string, at time.Time) {
	f.issue.State, f.issue.StateReason = github.IssueStateOpen, github.IssueReopened
	f.events = append(f.events, github.Event{ID: fmt.Sprintf("CE_%d", len(f.events)+1), Kind: github.EventReopened,
		Actor: actor, At: at})
}

// TestClosingLinksReadsWhatGitHubLinksAnIssueBy covers the third criterion at the texts of the
// pull request: every keyword of closing GitHub knows — with the number of the issue, with the
// repository and the number, or with the link of the issue —, in the title, in the description
// or in the message of a commit, the subject with its body, is a reference of closing. A neutral
// reference and a keyword in another sense link nothing.
func TestClosingLinksReadsWhatGitHubLinksAnIssueBy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pull    github.PullRequest
		commits []string
		want    []string
	}{
		{
			name: "neutral references",
			pull: github.PullRequest{Number: 7, Title: "M2-10: закрытие issue по флагу",
				Body: "Задача: #11\n\nRef #11, see #11, part of #11. Fixes: none."},
			want: nil,
		},
		{
			name: "every keyword with the number",
			pull: github.PullRequest{Body: "Closes #11, closes #12, CLOSED #13; fix #14, fixes #15, fixed #16; " +
				"resolve #17, resolves #18, resolved #19."},
			want: []string{`в описании PR: "Closes #11"`, `в описании PR: "closes #12"`, `в описании PR: "CLOSED #13"`,
				`в описании PR: "fix #14"`, `в описании PR: "fixes #15"`, `в описании PR: "fixed #16"`,
				`в описании PR: "resolve #17"`, `в описании PR: "resolves #18"`, `в описании PR: "resolved #19"`},
		},
		{
			name: "the repository with the number",
			pull: github.PullRequest{Body: "Fixes example/tp#11 and resolves MinistrBob/kilo-man#64."},
			want: []string{`в описании PR: "Fixes example/tp#11"`, `в описании PR: "resolves MinistrBob/kilo-man#64"`},
		},
		{
			name: "the link of the issue",
			pull: github.PullRequest{Body: "Fixed https://github.com/example/tp/issues/11."},
			want: []string{`в описании PR: "Fixed https://github.com/example/tp/issues/11"`},
		},
		{
			name: "a colon or a comma between the keyword and the reference",
			pull: github.PullRequest{Body: "Close: #11 and resolve, #12"},
			want: []string{`в описании PR: "Close: #11"`, `в описании PR: "resolve, #12"`},
		},
		{
			name: "keywords in another sense",
			pull: github.PullRequest{Body: "fixed the parser, see #11; closed the loop in #12; prefix #13; unresolved #14; " +
				"fixes bug#15."},
			want: nil,
		},
		{
			name: "the title",
			pull: github.PullRequest{Title: "fix #11: доработка", Body: "Задача: #11"},
			want: []string{`в заголовке PR: "fix #11"`},
		},
		{
			name:    "the messages of the commits, the subject with the body",
			pull:    github.PullRequest{Body: "Задача: #11"},
			commits: []string{"feat: работа", "fix: замечание\n\nResolves example/tp#11", "Fixed\n\n#11"},
			want:    []string{`в сообщении коммита 2: "Resolves example/tp#11"`, `в сообщении коммита 3: "Fixed\n\n#11"`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := closingLinks(tc.pull, tc.commits); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("closingLinks() = %q; want %q", got, tc.want)
			}
		})
	}
}

// TestAdmissionHoldsAMergeThatWouldCloseAnIssue covers the third criterion at the admission: a
// reference of closing in the title, in the description or in a commit of the pull request
// holds the merge with the cause, and the merge step sends nothing to GitHub. The hold stands
// as the texts stand; once they link nothing the admission passes.
func TestAdmissionHoldsAMergeThatWouldCloseAnIssue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *fixture)
		want   string
	}{
		{"description", func(f *fixture) { f.gh.pull.Body = "Задача: #11\n\nCloses #11" },
			`в описании PR: "Closes #11"`},
		{"title", func(f *fixture) { f.gh.pull.Title = "fix #11: доработка" },
			`в заголовке PR: "fix #11"`},
		{"commit message", func(f *fixture) {
			f.gh.commits = []string{"feat: работа", "fix: замечание\n\nResolves example/tp#11"}
		}, `в сообщении коммита 2: "Resolves example/tp#11"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 0)
			f.reviewedOn(headB, commentB, fixedOnB)
			tc.change(f)
			got := f.admit()
			if got.Admitted || got.Expected != headB || len(got.Reasons) != 1 ||
				!strings.HasPrefix(got.Reasons[0], "ссылка закрытия в PR #7") || !strings.Contains(got.Reasons[0], tc.want) {
				t.Errorf("Admit() = %+v; want удержан одной причиной со ссылкой %q", got, tc.want)
			}
			// Шаг мержа удерживает попытку в reviewed и ничего не отправляет в GitHub.
			count := len(events(t, f))
			merged := f.merge()
			if merged.Stage != store.StageReviewed || merged.Merge != "" || merged.Admission == nil ||
				!strings.HasPrefix(merged.Reason, MergeHeld+": ") || !strings.Contains(merged.Reason, tc.want) ||
				len(f.gh.merges) != 0 || len(events(t, f)) != count+1 {
				t.Errorf("Merge() = %+v, запросы %+v, записей %d (было %d); want удержан в reviewed без запроса мержа",
					merged, f.gh.merges, len(events(t, f)), count)
			}
			// Ссылки закрытия ушли из текстов: допуск проходит.
			f.gh.pull.Title, f.gh.pull.Body, f.gh.commits = "", "Задача: #11", nil
			if passed := f.admit(); !passed.Admitted || len(passed.Reasons) != 0 {
				t.Errorf("Admit() после правки текстов = %+v; want допустим", passed)
			}
		})
	}
}
