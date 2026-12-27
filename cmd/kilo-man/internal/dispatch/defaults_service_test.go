package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/queue"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// withoutModel removes the model of the roles from the policy of the fixture, so that the
// service has to take it from the file of the defaults of the installation.
func withoutModel(content string) string {
	return strings.Replace(content, "\t\"model\": \"provider/model\",\n", "", 1)
}

// withoutWorktrees removes the directory of the worktrees from the policy of the fixture.
func withoutWorktrees(content string) string {
	return regexp.MustCompile(`(?m)^\t"worktrees": ".*",\n`).ReplaceAllString(content, "")
}

// withoutAutomation removes the key agent.automation from the policy of the fixture, so that the
// service is turned over the leading by the file of the defaults alone.
func withoutAutomation(content string) string {
	return strings.Replace(content, "\t\"agent\": {\"automation\": true},\n", "", 1)
}

// versionOf is the version of a file of the settings: the SHA-256 of its bytes.
func fileVersion(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// writeDefaults writes the content as the file of the defaults of the installation next to the
// database of the fixture and returns the path of the file.
func (s *serviceFixture) writeDefaults(t *testing.T, content string) string {
	t.Helper()
	path := policy.DefaultsPath(s.dbPath)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestTheServiceTakesTheSettingsOfTheApplicationFromTheirEffectiveValues covers change 003 for
// the service that leads the tasks: the label, the method of the merge, the directory of the
// worktrees and the model of the roles are the effective values of the project, read with its
// policy before every round — from the file of the defaults of the installation when the policy
// names none of them. The config of the service names none of them: the issue is reserved by
// the label of the defaults, the developer is called with the model of the defaults in the
// directory of the defaults, and after the PASS the pull request is merged by the method of the
// defaults without an approval, as human.pr of the defaults says.
func TestTheServiceTakesTheSettingsOfTheApplicationFromTheirEffectiveValues(t *testing.T) {
	s := serviceFixtureWithDefaults(t, func(content string) string { return withoutWorktrees(withoutModel(content)) }, false,
		func(root string) string {
			return `{"human": {"pr": false, "close_issue": false}, "label": "km:ready", "merge_method": "squash",
		"model": "provider/defaults", "worktrees": "` + filepath.Join(root, "wt-of-defaults") + `"}`
		})
	f := s.fixture
	worktrees := filepath.Join(filepath.Dir(s.dbPath), "wt-of-defaults")
	s.gh.fakeGitHub.events[0].Label = "km:ready"
	s.gh.issueLabels = []string{"km:ready"}
	f.openPull(headA)
	round := s.round()
	if round.Poll == nil || round.Poll.Label != "km:ready" || len(round.Poll.Outcomes) != 1 ||
		round.Poll.Outcomes[0].State != queue.OutcomeReserved {
		t.Fatalf("опрос = %+v; want issue 11 зарезервирована по метке km:ready из умолчаний", round.Poll)
	}
	if got := stepOf(t, round); got.Stage != store.StageWaitingPRCI || len(f.roles.commands) != 1 {
		t.Fatalf("шаг = %+v, вызовы = %+v; want первая выдача developer", got, f.roles.commands)
	}
	if first := f.roles.commands[0]; first.Model != "provider/defaults" || first.Worktree != filepath.Join(worktrees, "issue-11") {
		t.Errorf("команда = модель %q, worktree %q; want модель и каталог worktree из умолчаний %s", first.Model,
			first.Worktree, worktrees)
	}

	// The checks pass and the reviewer publishes PASS during its call: the merge follows in the
	// round by the method of the defaults, and nobody is asked.
	block := verdictBlock(Pass, headA)
	f.publishComment(commentA, "IC_AAAA", reviewer, block, duringCall)
	f.roles.nextOutput = reviewerOutput(block, commentA)
	round = s.round()
	stepOf(t, round)
	if len(f.gh.merges) != 1 || f.gh.merges[0].method != github.MergeSquash {
		t.Fatalf("запросы мержа = %+v; want один запрос методом squash из умолчаний", f.gh.merges)
	}
	if open := noticesOf(t, f); len(open) != 0 {
		t.Errorf("обращения = %+v; want ни одного: human.pr = false из умолчаний", open)
	}
}

// TestATaskKeepsItsOwnWorktree covers change 003, section 5.4: worktrees acts for the tasks that
// got no directory yet; a task with a worktree of its own keeps its path whatever the policy and
// the defaults name.
func TestATaskKeepsItsOwnWorktree(t *testing.T) {
	s := serviceFixtureOf(t, nil, true)
	f := s.fixture
	ctx := context.Background()
	own := filepath.Join(filepath.Dir(s.dbPath), "own", "issue-11")
	if _, err := s.st.SetWorkspace(ctx, s.task.ID, own, "feature/11-issue"); err != nil {
		t.Fatalf("SetWorkspace() error = %v", err)
	}
	f.openPull(headA)
	stepOf(t, s.round())
	if len(f.roles.commands) != 1 || f.roles.commands[0].Worktree != own {
		t.Errorf("вызовы = %+v; want один вызов в worktree задачи %s, а не в каталоге политики %s", f.roles.commands,
			own, s.worktrees)
	}
}

// TestNewServiceRefusesAProjectWithoutAModelAndTakesTheFlagForTheRun covers change 003, sections
// 10 and 11: without an effective model the service does not start with the cause naming both
// files; the flag alone — the model of the config — is taken for this run and the roles are
// called with it, until a file names a model: from that reading on it acts.
func TestNewServiceRefusesAProjectWithoutAModelAndTakesTheFlagForTheRun(t *testing.T) {
	s := serviceFixtureWithDefaults(t, withoutModel, true, func(string) string { return `{"model": "provider/defaults"}` })
	f := s.fixture
	path := policy.DefaultsPath(s.dbPath)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	cause := "не задана модель ролей: назовите model в файле умолчаний " + path +
		" или в политике ТП " + s.svc.project.PolicyPath
	if _, err := NewService(s.st, s.gh, s.roles, s.cfg); err == nil || err.Error() != cause {
		t.Fatalf("NewService() без модели = %v; want отказ с причиной %q", err, cause)
	}

	// The flag with no effective value: taken for this run.
	s.cfg.Model = "provider/flag"
	s.svc = s.serveWith(s.gh, s.roles)
	f.openPull(headA)
	if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || len(f.roles.commands) != 1 ||
		f.roles.commands[0].Model != "provider/flag" {
		t.Fatalf("шаг = %+v, вызовы = %+v; want первый вызов с моделью флага provider/flag", got, f.roles.commands)
	}
	// A file names a model from now on: the next call goes by it.
	s.writeDefaults(t, `{"model": "provider/defaults"}`)
	f.publishComment(commentA, "IC_AAAA", reviewer, verdictBlock(Pass, headA), duringCall)
	f.roles.nextOutput = reviewerOutput(verdictBlock(Pass, headA), commentA)
	stepOf(t, s.round())
	if len(f.roles.commands) != 2 || f.roles.commands[1].Model != "provider/defaults" {
		t.Errorf("вызовы = %+v; want второй вызов с моделью из умолчаний provider/defaults", f.roles.commands)
	}
}

// TestTheServiceTakesANewIntervalAndLabelFromTheNextRoundOn covers change 003, section 5.4: an
// edit of the file of the defaults acts from the next reading — the next round polls by the new
// label and the service holds the new pause after it, without a restart.
func TestTheServiceTakesANewIntervalAndLabelFromTheNextRoundOn(t *testing.T) {
	s := serviceFixtureOf(t, nil, false)
	s.writeDefaults(t, `{"interval": "20s", "label": "status:ready"}`)
	s.fixture.openPull(headA)
	round := s.round()
	if round.Pause != 20*time.Second || round.Poll == nil || round.Poll.Label != "status:ready" {
		t.Fatalf("раунд = пауза %s, опрос %+v; want 20s и метка status:ready из умолчаний", round.Pause, round.Poll)
	}

	s.writeDefaults(t, `{"interval": "35s", "label": "km:ready"}`)
	round = s.round()
	if round.Pause != 35*time.Second || round.Poll == nil || round.Poll.Label != "km:ready" {
		t.Errorf("раунд после правки = пауза %s, опрос %+v; want 35s и метка km:ready со следующего раунда", round.Pause,
			round.Poll)
	}
}

// TestTheServiceWritesAboutTheDefaultsWhenTheirVersionChanges covers change 003, section 5.3, for
// the rounds of the service: the first round reports the file as the start of the service does,
// a round that finds another version — a file that changed, appeared or disappeared — reports it
// anew and names the version before, and a round whose files cannot be read reports nothing about
// the file.
func TestTheServiceWritesAboutTheDefaultsWhenTheirVersionChanges(t *testing.T) {
	s := serviceFixtureOf(t, nil, false)
	ctx := context.Background()
	path := policy.DefaultsPath(s.dbPath)
	absent := "умолчания: файл " + path + " отсутствует, действуют вшитые значения"
	// Without a file, a flag and a variable the pause of the rounds is the interval built in — 30 s,
	// as change 003 says —, and the file of 45 s below changes it from the next round on.
	round, err := s.svc.Round(ctx)
	if err != nil || round.Defaults != absent || round.Pause != 30*time.Second {
		t.Fatalf("первый раунд = %q, пауза %s, %v; want строка о файле без файла: %q и пауза 30s", round.Defaults,
			round.Pause, err, absent)
	}
	if round, err = s.svc.Round(ctx); err != nil || round.Defaults != "" {
		t.Fatalf("раунд без смены версии = %q, %v; want без строки об умолчаниях", round.Defaults, err)
	}

	first := `{"interval": "45s"}`
	s.writeDefaults(t, first)
	if round, err = s.svc.Round(ctx); err != nil || round.Defaults != "умолчания: файл "+path+", версия "+fileVersion(first)+
		", было "+fileVersion("{}") {
		t.Fatalf("раунд с появившимся файлом = %q, %v; want строка с новой версией и прежней — файла {}", round.Defaults, err)
	}
	if round, err = s.svc.Round(ctx); err != nil || round.Defaults != "" || round.Pause != 45*time.Second {
		t.Fatalf("раунд с тем же файлом = %q, пауза %s, %v; want без строки и пауза 45s", round.Defaults, round.Pause, err)
	}

	second := `{"interval": "50s"}`
	s.writeDefaults(t, second)
	if round, err = s.svc.Round(ctx); err != nil || round.Defaults != "умолчания: файл "+path+", версия "+fileVersion(second)+
		", было "+fileVersion(first) {
		t.Fatalf("раунд с изменённым файлом = %q, %v; want строка с новой версией и прежней — первой", round.Defaults, err)
	}

	// A file that cannot be used stops the round with its cause and says nothing of a version.
	s.writeDefaults(t, `{"lable": "status:ready"}`)
	if round, err = s.svc.Round(ctx); err != nil || !strings.Contains(round.PollError, path) || round.Defaults != "" ||
		round.Pause != 50*time.Second {
		t.Fatalf("раунд с недействительным файлом = %+v, %v; want остановлен с путём, без строки и с прежней паузой",
			round, err)
	}
	s.writeDefaults(t, second)
	if round, err = s.svc.Round(ctx); err != nil || round.Defaults != "" {
		t.Fatalf("раунд с возвращённым прежним файлом = %q, %v; want без строки: версия та же, о которой уже писали",
			round.Defaults, err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if round, err = s.svc.Round(ctx); err != nil || round.Defaults != absent+", было "+fileVersion(second) {
		t.Fatalf("раунд без файла = %q, %v; want строка об отсутствующем файле с прежней версией", round.Defaults, err)
	}
	// The empty file counts as the absent one: the same version, so nothing is written anew.
	s.writeDefaults(t, "{}")
	if round, err = s.svc.Round(ctx); err != nil || round.Defaults != "" {
		t.Fatalf("раунд с файлом {} = %q, %v; want без строки: у {} и отсутствующего файла одна версия", round.Defaults, err)
	}
}

// TestTheServiceStopsLeadingAProjectThatTakesTheAutomationFromTheDefaults covers change 003,
// «Ошибки и граничные случаи»: the file deleted while the service runs turns the leading of a
// project that takes agent.automation from it off from the next round — the project is passed by
// with the cause in the report and the task in flight is left where it stands —, and the file
// returned turns the leading on again.
const automationOfTheDefaults = `{"agent": {"automation": true}}`

func TestTheServiceStopsLeadingAProjectThatTakesTheAutomationFromTheDefaults(t *testing.T) {
	s := serviceFixtureWithDefaults(t, withoutAutomation, false, func(string) string { return automationOfTheDefaults })
	f := s.fixture
	ctx := context.Background()
	path := policy.DefaultsPath(s.dbPath)
	f.openPull(headA)
	if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || len(f.roles.commands) != 1 {
		t.Fatalf("шаг = %+v, вызовы = %+v; want первая выдача по agent.automation из умолчаний", got, f.roles.commands)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	round, err := s.svc.Round(ctx)
	if err != nil || round.Poll != nil || len(round.Steps) != 0 || !strings.Contains(round.Skipped, "agent.automation выключен") ||
		round.Defaults != "умолчания: файл "+path+" отсутствует, действуют вшитые значения, было "+fileVersion(automationOfTheDefaults) {
		t.Fatalf("раунд без файла = %+v, %v; want пропуск ТП с причиной и строка об исчезнувшем файле", round, err)
	}
	if attempt, err := s.st.ActiveAttempt(ctx, s.task.ID); err != nil || attempt.Stage != store.StageWaitingPRCI ||
		len(f.roles.commands) != 1 {
		t.Errorf("попытка = %+v, %v, вызовов %d; want оставлена в %s без нового вызова", attempt, err, len(f.roles.commands),
			store.StageWaitingPRCI)
	}

	s.writeDefaults(t, automationOfTheDefaults)
	if got := stepOf(t, s.round()); got.Stage != store.StageReviewing || len(f.roles.commands) != 2 ||
		f.roles.commands[1].Role != "reviewer" {
		t.Errorf("шаг после возвращения файла = %+v, вызовы = %+v; want служба ведёт задачу снова: выдан reviewer", got,
			f.roles.commands)
	}
}

// TestTheServiceKeepsTheAttemptWhereItStandsWhenTheModelDisappears covers change 003, «Ошибки и
// граничные случаи»: the file deleted while the service runs, the project keeping agent.automation
// in its policy and the model having lived in the file alone — the project is still led, and the
// step that would call a role is not performed with the cause of section 11; the attempt stands
// where it stood, and the file returned lets the step go from the next round on.
func TestTheServiceKeepsTheAttemptWhereItStandsWhenTheModelDisappears(t *testing.T) {
	s := serviceFixtureWithDefaults(t, withoutModel, true, func(string) string { return `{"model": "provider/defaults"}` })
	f := s.fixture
	ctx := context.Background()
	path := policy.DefaultsPath(s.dbPath)
	f.openPull(headA)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	round, err := s.svc.Round(ctx)
	if err != nil || round.Skipped != "" || round.PollError != "" || len(round.Steps) != 1 {
		t.Fatalf("раунд = %+v, %v; want ТП по-прежнему ведётся: один шаг", round, err)
	}
	cause := "не задана модель ролей: назовите model в файле умолчаний " + path + " или в политике ТП " + s.svc.project.PolicyPath
	if got := round.Steps[0]; got.Error != cause || got.Held || len(f.roles.commands) != 0 {
		t.Errorf("шаг = %+v, вызовы = %+v; want шаг не выполнен с причиной %q и ни одной роли", got, f.roles.commands, cause)
	}
	if attempt, err := s.st.ActiveAttempt(ctx, s.task.ID); err != nil || attempt.Stage != store.StageDeveloping {
		t.Errorf("попытка = %+v, %v; want стоит в %s", attempt, err, store.StageDeveloping)
	}
	if hold, err := s.st.StepHold(ctx, s.attempt.ID); err == nil {
		t.Errorf("право на шаг = %+v после невыполненного шага; want освобождено", hold)
	}

	s.writeDefaults(t, `{"model": "provider/defaults"}`)
	if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || len(f.roles.commands) != 1 {
		t.Errorf("шаг после возвращения файла = %+v, вызовы = %+v; want первая выдача developer", got, f.roles.commands)
	}
}
