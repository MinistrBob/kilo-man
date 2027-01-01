package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/github"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// The labels of the panel live in one table, ui/labels.json, that ui/labels.ts reads (change record
// 008, section 3, point 4). The label functions of reader.go stay the reference: every entry of the
// table equals the label of its key, every value the code knows is in the table, and the table has no
// table without a function.
func TestLabelsTableOfThePanelMatchesTheFunctionsOfGo(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "ui", "labels.json"))
	if err != nil {
		t.Fatalf("read ui/labels.json: %v", err)
	}
	var table map[string]map[string]string
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatalf("decode ui/labels.json: %v", err)
	}
	functions := map[string]func(string) string{
		"Stage":     StageLabel,
		"Kind":      KindLabel,
		"State":     StateLabel,
		"CallState": CallStateLabel,
	}
	// The values the code knows: every one is a key of its table. The empty stage is the queue.
	known := map[string][]string{
		"Stage":     {""},
		"Kind":      {store.EventInterrupt, store.EventResume, store.EventDecision},
		"State":     {github.CISuccess, github.CIPending, github.CIFailure},
		"CallState": {store.CallActive, store.CallStopped, store.CallUnknown},
	}
	for _, stage := range []string{store.StageDeveloping, store.StageWaitingPR, store.StageWaitingPRCI,
		store.StageWaitingReview, store.StageReviewing, store.StageRework, store.StageReviewed,
		store.StageNeedsHuman, store.StageTargetCI, store.StageClosing, store.StageUnsuccessful, store.StageDone,
		StatusCancelled, StatusDoneByCoordinator} {
		known["Stage"] = append(known["Stage"], stage)
	}

	if len(table) != len(functions) {
		t.Errorf("ui/labels.json has %d tables, reader.go has %d label functions", len(table), len(functions))
	}
	for name, label := range functions {
		entries := table[name]
		if len(entries) == 0 {
			t.Errorf("ui/labels.json has no table %q", name)
			continue
		}
		for key, want := range entries {
			if got := label(key); got != want {
				t.Errorf("%s(%q) = %q, the table says %q", name, key, got, want)
			}
		}
		for _, key := range known[name] {
			if _, ok := entries[key]; !ok {
				t.Errorf("ui/labels.json: the table %q has no key %q", name, key)
			}
		}
	}
	for name := range table {
		if _, ok := functions[name]; !ok {
			t.Errorf("ui/labels.json: the table %q has no label function in reader.go", name)
		}
	}
}
