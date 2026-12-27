package dispatch

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// TestTheServiceLeadsAProjectOnlyUnderAgentAutomation covers the key agent.automation: with the
// key off or absent the service passes the project by — the label is not polled, nothing is
// reserved, no role is called, and the cause is in the report of the round —, while the commands
// of the command line work for the project as before: a reserve and a step of the dispatcher
// issue the first call. With the key on the same fixture leads the task as every service test
// does.
func TestTheServiceLeadsAProjectOnlyUnderAgentAutomation(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(content string) string
	}{
		{name: "off", edit: func(content string) string {
			return strings.Replace(content, `"automation": true`, `"automation": false`, 1)
		}},
		{name: "absent", edit: func(content string) string {
			return strings.Replace(content, "\t\"agent\": {\"automation\": true},\n", "", 1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := serviceFixtureOf(t, tc.edit, false)
			f := s.fixture
			ctx := context.Background()
			asks := 0
			s.gh.asked = func() { asks++ }
			f.openPull(headA)
			for i := 0; i < 3; i++ {
				round, err := s.svc.Round(ctx)
				if err != nil || round.Poll != nil || round.PollError != "" || len(round.Steps) != 0 ||
					!strings.Contains(round.Skipped, "agent.automation выключен в политике ТП example/tp") {
					t.Fatalf("раунд %d = %+v, %v; want пропуск ТП с причиной, без опроса и шагов", i, round, err)
				}
			}
			if asks != 0 || len(f.roles.commands) != 0 || len(f.roles.assigned) != 0 {
				t.Errorf("запросов опроса %d, вызовов %d, назначений %d; want ничего", asks,
					len(f.roles.commands), len(f.roles.assigned))
			}
			if tasks, err := s.st.Tasks(ctx); err != nil || len(tasks) != 0 {
				t.Errorf("Tasks() = %+v, %v; want ни одной задачи: служба ничего не резервирует", tasks, err)
			}

			// The command reserve and the command dispatch work for the project as before.
			reserved, err := s.st.Reserve(ctx, f.gh.issue, 2)
			if err != nil {
				t.Fatalf("Reserve() error = %v", err)
			}
			lead, _, err := s.svc.dispatchers(ctx, reserved.Task)
			if err != nil {
				t.Fatalf("dispatchers() error = %v", err)
			}
			if got, err := lead.Step(ctx, reserved.Task.ID); err != nil || got.Stage != store.StageWaitingPRCI ||
				len(f.roles.commands) != 1 || f.roles.commands[0].Role != runner.RoleDeveloper {
				t.Errorf("шаг команды dispatch = %+v, %v, вызовы %+v; want первый вызов developer", got, err, f.roles.commands)
			}
		})
	}

	t.Run("on", func(t *testing.T) {
		s := serviceFixtureOf(t, nil, false)
		s.fixture.openPull(headA)
		if got := stepOf(t, s.round()); got.Stage != store.StageWaitingPRCI || len(s.fixture.roles.commands) != 1 {
			t.Fatalf("шаг = %+v; want первый вызов developer: с ключом служба ведёт задачу", got)
		}
	})
}

// TestTheServiceStopsLeadingAProjectWhosePolicyTurnsTheLeadingOff covers the policy that changes
// while the service runs: the service reads it anew before every round, so a project whose key
// is turned off is passed by from the next round on — the task in flight is left where it
// stands —, a policy that cannot be read keeps the round from acting with its cause, and so does
// a file of the defaults of the installation that cannot be used.
func TestTheServiceStopsLeadingAProjectWhosePolicyTurnsTheLeadingOff(t *testing.T) {
	s := serviceFixtureOf(t, autoPolicy, false)
	f := s.fixture
	ctx := context.Background()
	f.openPull(headA)
	stepOf(t, s.round())
	if len(f.roles.commands) != 1 {
		t.Fatalf("вызовов %d; want 1", len(f.roles.commands))
	}
	path := s.svc.project.PolicyPath
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	turnedOff := strings.Replace(string(content), `"automation": true`, `"automation": false`, 1)
	if turnedOff == string(content) {
		t.Fatal("в политике фикстуры нет ключа agent.automation")
	}
	if err := os.WriteFile(path, []byte(turnedOff), 0644); err != nil {
		t.Fatal(err)
	}
	round, err := s.svc.Round(ctx)
	if err != nil || !strings.Contains(round.Skipped, "agent.automation выключен") || round.Poll != nil ||
		len(round.Steps) != 0 || len(f.roles.commands) != 1 {
		t.Fatalf("раунд после выключения ключа = %+v, %v, вызовов %d; want пропуск без нового вызова", round, err,
			len(f.roles.commands))
	}
	if attempt, err := s.st.ActiveAttempt(ctx, s.task.ID); err != nil || attempt.Stage != store.StageWaitingPRCI {
		t.Errorf("попытка = %+v, %v; want оставлена в %s", attempt, err, store.StageWaitingPRCI)
	}

	// A policy that cannot be read blocks the round with its cause.
	if err := os.WriteFile(path, []byte("{"), 0644); err != nil {
		t.Fatal(err)
	}
	round, err = s.svc.Round(ctx)
	if err != nil || round.Poll != nil || !strings.Contains(round.PollError, "политика") || len(round.Steps) != 0 {
		t.Fatalf("раунд с нечитаемой политикой = %+v, %v; want без действий с причиной", round, err)
	}

	// The file of the defaults of the installation is read anew in the same moment: a file that
	// cannot be used keeps the round with its path and its cause, and a corrected file lets the
	// round act again from the next one on.
	if err := os.WriteFile(path, content, 0644); err != nil {
		t.Fatal(err)
	}
	defaults := policy.DefaultsPath(s.dbPath)
	if err := os.WriteFile(defaults, []byte(`{"lable": "status:ready"}`), 0644); err != nil {
		t.Fatal(err)
	}
	cause := "умолчания " + defaults + `: недействительны: неизвестный ключ "lable"`
	round, err = s.svc.Round(ctx)
	if err != nil || round.Poll != nil || !strings.Contains(round.PollError, cause) || len(round.Steps) != 0 ||
		len(f.roles.commands) != 1 {
		t.Fatalf("раунд с недействительными умолчаниями = %+v, %v, вызовов %d; want без действий с причиной умолчаний",
			round, err, len(f.roles.commands))
	}
	if err := os.WriteFile(defaults, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	stepOf(t, s.round())
}

// TestServePassesAProjectByWithoutFailing covers the command coordinator --lead with a project
// whose policy does not turn the leading over to the service: the service starts, every round
// passes the project by with the cause, and the service neither fails nor ends on its own. The
// policy names a pause of 5 ms, so that the rounds follow each other quickly.
func TestServePassesAProjectByWithoutFailing(t *testing.T) {
	s := serviceFixtureOf(t, func(content string) string {
		return strings.Replace(strings.Replace(content, `"automation": true`, `"automation": false`, 1),
			`"owner"`, `"interval": "5ms", "owner"`, 1)
	}, false)
	asks := 0
	s.gh.asked = func() { asks++ }
	rounds := make(chan RoundReport, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = s.svc.Serve(ctx, func(round RoundReport, err error) {
			if err != nil {
				t.Errorf("раунд завершился ошибкой %v; want раунды без ошибки", err)
			}
			rounds <- round
		})
	}()
	seen := 0
	for seen < 3 {
		select {
		case round := <-rounds:
			if !strings.Contains(round.Skipped, "agent.automation выключен") || round.Poll != nil || len(round.Steps) != 0 {
				t.Fatalf("раунд = %+v; want пропуск ТП с причиной", round)
			}
			seen++
		case <-time.After(30 * time.Second):
			t.Fatal("служба не прошла раунды за 30 с")
		}
	}
	cancel()
	if asks != 0 || len(s.fixture.roles.commands) != 0 {
		t.Errorf("запросов опроса %d, вызовов %d; want ничего", asks, len(s.fixture.roles.commands))
	}
}
