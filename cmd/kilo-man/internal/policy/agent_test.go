package policy

import (
	"errors"
	"strings"
	"testing"
)

// TestLoadReadsTheBranchAutoupdate covers the object agent: without the key the update of the
// branch of the task waits for the human; agent.branch_autoupdate = true turns it over to the
// coordinator, and false named aloud reads as absent. An unknown key of the object, a value that
// is not a boolean and an object that is not an object are refused with the cause.
func TestLoadReadsTheBranchAutoupdate(t *testing.T) {
	loaded, err := Load(write(t, "policy.json", manual))
	if err != nil || loaded.UpdatesTheBranch() || len(loaded.Agent) != 0 {
		t.Fatalf("Load() без ключа = %+v, %v; want обновление ветки выключено", loaded.Agent, err)
	}
	for name, content := range map[string]string{
		"on":  edit(`"repo"`, `"agent": {"branch_autoupdate": true}, "repo"`),
		"off": edit(`"repo"`, `"agent": {"branch_autoupdate": false}, "repo"`),
	} {
		loaded, err := Load(write(t, "agent.json", content))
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
		loaded, err := Load(write(t, "refused.json", tc.content))
		if err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Load() = %+v, %v; want %v с причиной %q", tc.name, loaded, err, ErrInvalid, tc.want)
		}
	}
}
