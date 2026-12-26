package policy

import (
	"errors"
	"strings"
	"testing"
)

// TestLoadReadsTheAutomationOfTheAgent covers agent.automation: without the key the service leads
// no task of the project; true turns the leading over to the service, and false named aloud
// reads as absent. The key automation of the root stays what it was — false or absent —, and its
// true is refused with the name of the key that turns the leading on. An unknown key of the
// object, a value that is not a boolean and an object that is not an object are refused with the
// cause.
func TestLoadReadsTheAutomationOfTheAgent(t *testing.T) {
	loaded, err := load(t, write(t, "policy.json", manual))
	if err != nil || loaded.LeadsByItself() || loaded.Automation {
		t.Fatalf("Load() без ключа = %+v, %v; want ведение задач выключено", loaded.Agent, err)
	}
	for name, content := range map[string]string{
		"on":  edit(`"repo"`, `"agent": {"automation": true}, "repo"`),
		"off": edit(`"repo"`, `"agent": {"automation": false}, "repo"`),
	} {
		loaded, err := load(t, write(t, "agent.json", content))
		if err != nil || loaded.LeadsByItself() != (name == "on") || len(loaded.Agent) != 1 {
			t.Errorf("Load() с agent.automation %s = %+v, %v; want LeadsByItself() = %t", name, loaded.Agent, err, name == "on")
		}
	}
	// Both keys of the object read together.
	both := edit(`"repo"`, `"agent": {"automation": true, "branch_autoupdate": true}, "repo"`)
	if loaded, err := load(t, write(t, "both.json", both)); err != nil || !loaded.LeadsByItself() ||
		!loaded.UpdatesTheBranch() || len(loaded.Agent) != 2 {
		t.Errorf("Load() с обоими ключами = %+v, %v; want оба включены", loaded.Agent, err)
	}
	for _, tc := range []struct{ name, content, want string }{
		{"not a boolean", edit(`"repo"`, `"agent": {"automation": "yes"}, "repo"`), "agent.automation"},
		{"not an object", edit(`"repo"`, `"agent": true, "repo"`), "agent"},
		{"not a key of the root", edit(`"repo"`, `"agent.automation": true, "repo"`), `неизвестный ключ "agent.automation"`},
		{"the root key turned on", edit(`"repo"`, `"automation": true, "repo"`),
			"ключ automation: фоновая выдача включается ключом agent.automation политики ТП; здесь оставьте false"},
	} {
		loaded, err := load(t, write(t, "refused.json", tc.content))
		if err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Load() = %+v, %v; want %v с причиной %q", tc.name, loaded, err, ErrInvalid, tc.want)
		}
	}
}

// TestLoadReadsTheBranchAutoupdate covers the object agent: without the key the update of the
// branch of the task waits for the human; agent.branch_autoupdate = true turns it over to the
// coordinator, and false named aloud reads as absent. An unknown key of the object, a value that
// is not a boolean and an object that is not an object are refused with the cause.
func TestLoadReadsTheBranchAutoupdate(t *testing.T) {
	loaded, err := load(t, write(t, "policy.json", manual))
	if err != nil || loaded.UpdatesTheBranch() || len(loaded.Agent) != 0 {
		t.Fatalf("Load() без ключа = %+v, %v; want обновление ветки выключено", loaded.Agent, err)
	}
	for name, content := range map[string]string{
		"on":  edit(`"repo"`, `"agent": {"branch_autoupdate": true}, "repo"`),
		"off": edit(`"repo"`, `"agent": {"branch_autoupdate": false}, "repo"`),
	} {
		loaded, err := load(t, write(t, "agent.json", content))
		if err != nil || loaded.UpdatesTheBranch() != (name == "on") || len(loaded.Agent) != 1 {
			t.Errorf("Load() с agent.branch_autoupdate %s = %+v, %v; want UpdatesTheBranch() = %t", name, loaded.Agent,
				err, name == "on")
		}
		// The rest of the policy reads as it does without the object.
		if err != nil || len(loaded.Human) != len(HumanFlags) || !sameHuman(loaded.Human) || loaded.Repo != "example/tp" {
			t.Errorf("Load() с объектом agent %s = %+v, %v; want прочие настройки без изменений", name, loaded, err)
		}
	}
	for _, tc := range []struct{ name, content, want string }{
		{"unknown agent key", edit(`"repo"`, `"agent": {"branch_update": true}, "repo"`),
			`неизвестный ключ "agent.branch_update"`},
		{"not a boolean", edit(`"repo"`, `"agent": {"branch_autoupdate": "yes"}, "repo"`), "agent.branch_autoupdate"},
		{"not an object", edit(`"repo"`, `"agent": true, "repo"`), "agent"},
		{"not a key of the root", edit(`"repo"`, `"branch_autoupdate": true, "repo"`), `неизвестный ключ "branch_autoupdate"`},
	} {
		loaded, err := load(t, write(t, "refused.json", tc.content))
		if err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Load() = %+v, %v; want %v с причиной %q", tc.name, loaded, err, ErrInvalid, tc.want)
		}
	}
}
