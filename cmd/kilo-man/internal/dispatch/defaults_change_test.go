package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/notice"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// The installation of change 003, section 4, over the file of the defaults of section 2: the
// project A names no setting of the application and takes them from the file and from the
// program; the project B names five of them in its policy.
const (
	installationDefaults = `{
	"human": {"pr": false},
	"agent": {"automation": true},
	"app_checks": false,
	"label": "status:ready",
	"merge_method": "squash",
	"interval": "30s",
	"model": "provider/model",
	"worktrees": "/work"
}`
	projectA = `{
	"repo": "example/tp-a",
	"branches": {"working": "origin/develop", "release": "origin/main"},
	"checks": [{"source": "github-actions", "name": "ci"}],
	"paths": ["cmd/"],
	"reviewer": "km-reviewer",
	"initiators": ["km-owner"],
	"spec": {
		"repo": "/work/example/tp-a/tp",
		"path": "docs/spec.md",
		"ref": "origin/develop",
		"accepted": "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	}
}`
	projectB = `{
	"repo": "example/tp-b",
	"branches": {"working": "origin/develop", "release": "origin/main"},
	"checks": [{"source": "github-actions", "name": "ci"}],
	"paths": ["src/"],
	"reviewer": "km-reviewer",
	"initiators": ["km-owner"],
	"spec": {
		"repo": "/work/example/tp-b/tp",
		"path": "docs/spec.md",
		"ref": "origin/develop",
		"accepted": "b2c3d4e5f60718293a4b5c6d7e8f9012345678a9"
	},
	"human": {"pr": true, "exception": false},
	"agent": {"automation": false, "branch_autoupdate": true},
	"label": "km:ready",
	"merge_method": "merge"
}`
)

// approvedAt is the time of the approval of the owner in the tests of the file of the defaults.
var approvedAt = time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)

// policies are the two target projects of the installation by name, with the identity of their
// repository in the store and the content of the policy of each.
var policies = []struct{ name, repo, content string }{
	{"example/tp-a", "R_kgDOA", projectA}, {"example/tp-b", "R_kgDOB", projectB},
}

// installation is the installation of the tests of the file of the defaults: the store, the two
// projects with a task and an attempt each, and the rule of each policy as the file of the
// defaults stands now, by the name of the project.
type installation struct {
	t   *testing.T
	st  *store.Store
	dir string
	// made is the attempt of the task of the project, by name; rule the rule of its policy as
	// the file of the defaults stands now.
	made map[string]int64
	rule map[string]*Exception
}

// policyOf returns the path of the file of the policy of the project in the directory.
func policyOf(dir, name string) string {
	return filepath.Join(dir, strings.TrimPrefix(name, "example/")+".json")
}

// newInstallation opens a database in a directory of its own, writes the policies of the projects
// next to it, reserves a task of each and writes the content as the file of the defaults.
func newInstallation(t *testing.T, defaults string) *installation {
	t.Helper()
	in := &installation{t: t, dir: t.TempDir(), made: map[string]int64{}, rule: map[string]*Exception{}}
	st, err := store.Open(filepath.Join(in.dir, "km.sqlite"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() { st.Close() })
	in.st = st
	for _, project := range policies {
		if err := os.WriteFile(policyOf(in.dir, project.name), []byte(project.content), 0644); err != nil {
			t.Fatal(err)
		}
		reserved, err := st.Reserve(context.Background(), github.Issue{RepoID: project.repo,
			IssueID: "I_" + project.repo, Number: 8, Title: "Задача", Body: "Тело",
			URL: "https://github.com/" + project.name + "/issues/8"}, 2)
		if err != nil {
			t.Fatalf("Reserve(%s) error = %v", project.name, err)
		}
		in.made[project.name] = reserved.Attempt.ID
	}
	in.edit(defaults)
	return in
}

// edit writes the content as the file of the defaults of the installation and reads both policies
// with it, as every reader of a policy does: the rules stand under the file as it is now.
func (in *installation) edit(content string) {
	in.t.Helper()
	if err := os.WriteFile(policy.DefaultsPath(in.st.Path()), []byte(content), 0644); err != nil {
		in.t.Fatal(err)
	}
	for _, project := range policies {
		loaded, err := policy.Load(in.st.Path(), policyOf(in.dir, project.name))
		if err != nil {
			in.t.Fatalf("Load(%s) над умолчаниями %q error = %v", project.name, content, err)
		}
		in.rule[project.name] = ExceptionOf(&loaded)
	}
}

// waitOf is the wait of the project for the approval of a change of the gates of its pull request,
// as the dispatcher asks it under the rule of the project; human.protected is on for both projects
// over the file of section 2, whoever names human.pr.
func (in *installation) waitOf(name string) store.Notice {
	rule, repo := in.rule[name], ""
	for _, project := range policies {
		if project.name == name {
			repo = project.repo
		}
	}
	return store.Notice{RepoID: repo, AttemptID: in.made[name], Kind: ProtectedKind, Object: "PR #8", Version: headB,
		Reason: "PR #8 на " + headB + " изменяет гейты, нужно отдельное одобрение владельца (human.protected = true, " +
			"политика " + rule.Version + ")", Question: "Разрешить изменение гейтов в PR #8?",
		Options: []store.Option{{Action: notice.ActionApprove, Title: "Разрешить"},
			{Action: notice.ActionReject, Title: "Нет"}}, Number: 8,
		Discussion: "https://github.com/" + name + "/pull/8", PolicyVersion: rule.Version,
		DefaultsVersion: rule.DefaultsVersion, FlagsVersion: rule.FlagsVersion}
}

// counts counts the open and the superseded notices and the delivery events of the store.
func (in *installation) counts() (open, superseded, deliveries int) {
	in.t.Helper()
	db, err := sql.Open("sqlite", "file:"+in.st.Path()+"?_pragma=foreign_keys(1)")
	if err != nil {
		in.t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM notices WHERE state = ?),
		(SELECT count(*) FROM notices WHERE state = ?), (SELECT count(*) FROM deliveries)`,
		store.NoticeOpen, store.NoticeSuperseded).Scan(&open, &superseded, &deliveries); err != nil {
		in.t.Fatal(err)
	}
	return open, superseded, deliveries
}

// otherEdits are the edits of the file of the defaults that change no flag of the project: the
// version of the defaults changes, the fold of the effective flags does not.
var otherEdits = []struct{ name, old, new string }{
	{"interval", `"interval": "30s"`, `"interval": "1m"`},
	{"label", `"label": "status:ready"`, `"label": "km:ready"`},
	{"merge_method", `"merge_method": "squash"`, `"merge_method": "merge"`},
	{"model", `"model": "provider/model"`, `"model": "other/model"`},
	{"worktrees", `"worktrees": "/work"`, `"worktrees": "/srv/work"`},
	{"app_checks", `"app_checks": false`, `"app_checks": true`},
}

// TestTheEditOfTheOtherSettingsOfTheDefaultsReplacesNoNotice covers the contract of #123 for the
// settings of the file of the defaults that are no flag: the projects A and B of change 003,
// section 4, wait for the approval of the owner over the file of section 2; the operator edits
// interval, label, merge_method, model, worktrees or app_checks. The version of the defaults
// changes and the fold of neither project does: the repeated call of each project finds its
// notice — the identifier and the event of the delivery stand, nothing is stored, and the notice
// keeps the version of the defaults it was asked under.
func TestTheEditOfTheOtherSettingsOfTheDefaultsReplacesNoNotice(t *testing.T) {
	for _, tc := range otherEdits {
		t.Run(tc.name, func(t *testing.T) {
			in := newInstallation(t, installationDefaults)
			ctx := context.Background()
			first := map[string]store.Notice{}
			for _, project := range policies {
				stored, created, err := in.st.WaitForDecision(ctx, in.waitOf(project.name))
				if err != nil || !created {
					t.Fatalf("WaitForDecision(%s) = %+v, %t, %v; want сохранённое обращение", project.name, stored, created, err)
				}
				first[project.name] = stored
			}
			in.edit(strings.Replace(installationDefaults, tc.old, tc.new, 1))
			for _, project := range policies {
				rule := in.rule[project.name]
				if rule.DefaultsVersion == first[project.name].DefaultsVersion || rule.FlagsVersion != first[project.name].FlagsVersion {
					t.Fatalf("%s после правки: версия умолчаний %q (было %q), свёртка %q (было %q); want иная версия и та же свёртка",
						project.name, rule.DefaultsVersion, first[project.name].DefaultsVersion, rule.FlagsVersion,
						first[project.name].FlagsVersion)
				}
				again, created, err := in.st.WaitForDecision(ctx, in.waitOf(project.name))
				if err != nil || created || again.ID != first[project.name].ID || again.DefaultsVersion != first[project.name].DefaultsVersion {
					t.Errorf("%s: повторный WaitForDecision() = %+v, %t, %v; want обращение %+v: правка %s обращение не трогает",
						project.name, again, created, err, first[project.name], tc.name)
				}
				if delivery, err := in.st.Delivery(ctx, again.ID); err != nil || delivery.State != store.DeliveryPending {
					t.Errorf("%s: Delivery(%d) = %+v, %v; want прежнее ожидаемое событие", project.name, again.ID, delivery, err)
				}
			}
			if open, _, deliveries := in.counts(); open != 2 || deliveries != 2 {
				t.Errorf("открыто %d, событий доставки %d; want 2 и 2", open, deliveries)
			}
		})
	}
}

// TestTheEditOfAFlagOfTheDefaultsReplacesTheNoticeOfTheProjectThatTakesItFromTheFile covers the
// contract of #123 for a flag: with the notices of both projects open, the operator turns
// human.pr on in the file of the defaults. The fold of A changes — A takes the flag from the
// file —, and its notice is replaced: the former is superseded, the new one carries the values
// that act now, and an answer by the former identifier decides nothing. The fold of B stands — B
// names human.pr in its policy —, and so does its notice.
func TestTheEditOfAFlagOfTheDefaultsReplacesTheNoticeOfTheProjectThatTakesItFromTheFile(t *testing.T) {
	in := newInstallation(t, installationDefaults)
	ctx := context.Background()
	first := map[string]store.Notice{}
	for _, project := range policies {
		stored, _, err := in.st.WaitForDecision(ctx, in.waitOf(project.name))
		if err != nil {
			t.Fatalf("WaitForDecision(%s) error = %v", project.name, err)
		}
		first[project.name] = stored
	}
	if first["example/tp-a"].FlagsVersion == first["example/tp-b"].FlagsVersion {
		t.Fatalf("свёртки A и B равны %q; want разные: A берёт human.pr из умолчаний, B — из политики",
			first["example/tp-a"].FlagsVersion)
	}
	in.edit(strings.Replace(installationDefaults, `"human": {"pr": false}`, `"human": {"pr": true}`, 1))
	for _, name := range []string{"example/tp-a", "example/tp-b"} {
		again, created, err := in.st.WaitForDecision(ctx, in.waitOf(name))
		if err != nil {
			t.Fatalf("WaitForDecision(%s) после правки error = %v", name, err)
		}
		if name == "example/tp-a" {
			if !created || again.ID == first[name].ID || again.FlagsVersion == first[name].FlagsVersion ||
				again.DefaultsVersion != in.rule[name].DefaultsVersion || again.FlagsVersion != in.rule[name].FlagsVersion {
				t.Errorf("A: повторный WaitForDecision() = %+v, %t; want новое обращение с текущими величинами", again, created)
			}
			if former, _ := in.st.Notice(ctx, first[name].ID); former.State != store.NoticeSuperseded {
				t.Errorf("A: прежнее обращение = %+v; want заменённое", former)
			}
			if _, err := in.st.ResolveNotice(ctx, first[name].ID, store.Answer{Action: notice.ActionApprove, Author: "km-owner",
				CommentID: "IC_1", CommentURL: "u", At: approvedAt}); !errors.Is(err, store.ErrNoticeClosed) {
				t.Errorf("A: ResolveNotice(заменённого) error = %v; want %v", err, store.ErrNoticeClosed)
			}
			continue
		}
		if created || again.ID != first[name].ID {
			t.Errorf("B: повторный WaitForDecision() = %+v, %t; want обращение %+v: у ТП с human.pr в политике оно остаётся",
				again, created, first[name])
		}
	}
	if open, superseded, deliveries := in.counts(); open != 2 || superseded != 1 || deliveries != 3 {
		t.Errorf("открыто %d, заменено %d, событий доставки %d; want 2, 1, 3", open, superseded, deliveries)
	}
}

// TestTheDecisionIsTakenBackByTheFlagsOfTheProjectThatChangedAndStandsInTheOther covers change
// 003, section 7.5, over the same two projects: the owner approved both notices under the file of
// section 2. An edit of interval changes the version of the defaults and takes back no decision.
// The edit of human.pr takes back the decision of A — its fold changed — with the cause naming
// the folds, and the decision of B stands: the check before the action takes the fold of the
// flags and no version of the defaults.
func TestTheDecisionIsTakenBackByTheFlagsOfTheProjectThatChangedAndStandsInTheOther(t *testing.T) {
	in := newInstallation(t, installationDefaults)
	ctx := context.Background()
	decided := map[string]store.Decision{}
	for _, project := range policies {
		opened, _, err := in.st.WaitForDecision(ctx, in.waitOf(project.name))
		if err != nil {
			t.Fatalf("WaitForDecision(%s) error = %v", project.name, err)
		}
		decision, err := in.st.ResolveNotice(ctx, opened.ID, store.Answer{Action: notice.ActionApprove, Author: "km-owner",
			CommentID: "IC_" + project.repo, CommentURL: "u", At: approvedAt})
		if err != nil || decision.FlagsVersion != opened.FlagsVersion || decision.DefaultsVersion != opened.DefaultsVersion {
			t.Fatalf("ResolveNotice(%s) = %+v, %v; want решение с величинами своего обращения %+v", project.name, decision,
				err, opened)
		}
		decided[project.name] = decision
	}
	in.edit(strings.Replace(installationDefaults, `"interval": "30s"`, `"interval": "1m"`, 1))
	for _, project := range policies {
		rule := in.rule[project.name]
		if stands, err := notice.Recheck(ctx, in.st, decided[project.name], rule.Version, headB, rule.FlagsVersion); err != nil || !stands {
			t.Errorf("%s после правки interval: Recheck() = %t, %v; want решение стоит: версия умолчаний сама ничего не снимает",
				project.name, stands, err)
		}
	}
	in.edit(strings.Replace(installationDefaults, `"human": {"pr": false}`, `"human": {"pr": true}`, 1))
	a, b := in.rule["example/tp-a"], in.rule["example/tp-b"]
	if stands, err := notice.Recheck(ctx, in.st, decided["example/tp-b"], b.Version, headB, b.FlagsVersion); err != nil || !stands {
		t.Errorf("B после правки human.pr: Recheck() = %t, %v; want решение стоит: свёртка B не изменилась", stands, err)
	}
	if stands, err := notice.Recheck(ctx, in.st, decided["example/tp-a"], a.Version, headB, a.FlagsVersion); err != nil || stands {
		t.Errorf("A после правки human.pr: Recheck() = %t, %v; want решение снято: свёртка A изменилась", stands, err)
	}
	revoked, err := in.st.Decision(ctx, decided["example/tp-a"].NoticeID)
	want := fmt.Sprintf("действующие флаги изменились: решение принято при свёртке %s, сейчас %s",
		decided["example/tp-a"].FlagsVersion, a.FlagsVersion)
	if err != nil || revoked.RevokedAt.IsZero() || revoked.RevokedBecause != want {
		t.Errorf("Decision(A) = %+v, %v; want снятое решение с причиной %q", revoked, err, want)
	}
	if kept, _ := in.st.Decision(ctx, decided["example/tp-b"].NoticeID); !kept.RevokedAt.IsZero() {
		t.Errorf("Decision(B) = %+v; want решение не отменено", kept)
	}
}
