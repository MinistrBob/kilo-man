package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// The journal of the changes of the settings (record 006, section 5, points 10 and 11; the
// decisions В3, Б3 and П4): settings-changes.jsonl in the directory of the data — /data/km in the
// container —, one line of JSON by every saving of the panel, in the same request after the file
// is replaced. The line names the author — the owner of the login, the flag --user —, the time in
// UTC, the object, the file, the versions before and after and the keys that changed with their
// values. The model of the settings shows the last entries of its object without the author (Б3)
// and says when the file on the disk is not the one after the last entry: changed outside the
// panel, or never written by it. An edit of the operator on the host leaves no entry. There is no
// rotation; the file is part of the backup of the directory of the data.

// journalFile is the journal of the changes of the settings in the directory of the data.
const journalFile = "settings-changes.jsonl"

// journalLimit is how many last entries of its object the model of the settings shows.
const journalLimit = 20

// settingsChange is one entry of the journal — what a saving changed (record 006, section 5,
// point 10): the time in UTC and the author, the object — the project owner/name, empty for the
// defaults —, the file, the versions before and after and the keys that changed with their values
// before and after. data is the directory of the data the journal lies in; it is not written.
type settingsChange struct {
	At      time.Time
	User    string
	Project string
	Path    string
	Before  string
	After   string
	Changed []ChangedKey
	data    string
}

// ChangedKey is a key a saving changed: its dotted name and its value before and after as the
// text of JSON — nil before when the file did not name the key, nil after when it is gone.
type ChangedKey struct {
	Name   string
	Before json.RawMessage
	After  json.RawMessage
}

// Change is one entry of the journal as the model of the settings shows it (record 006, section 4,
// point 1): the time, the file, the versions and the keys — without the author, who stands in the
// file of the journal alone (Б3), and without the object, which is the one of the page.
type Change struct {
	At      time.Time
	Path    string
	Before  string
	After   string
	Changed []ChangedKey
}

// The steps of the journal the tests of the panel interrupt, as a failure of the disk would. The
// service runs with afterJournalTemporary nil.
var (
	// journalEntry is the step after the replacement of the file: the entry of the journal. The
	// service runs appendJournal; its error is not the saving's — the file is replaced already,
	// and the answer is 200 by Replaced (П4).
	journalEntry = appendJournal
	// afterJournalTemporary stands between the temporary file of the journal — written and read
	// back — and its renaming over the journal. Its error ends the entry with the temporary file
	// removed and the former journal in place.
	afterJournalTemporary func(path, temporary string) error
)

// appendJournal adds the change to the journal in the directory of the data (record 006, section
// 5, point 10): the journal is read as it stands, the line comes after the last one, and the whole
// is put over the journal by a temporary file with the rights 0600, read back and renamed — so a
// reader sees either the former journal or the new one, whole, and the rights of the journal are
// 0600 after every writing, whoever changed them. A refusal on any step leaves the former journal
// in place and removes the temporary file. The saving calls it under savingLock, so the lines of
// two savings never meet.
func appendJournal(change settingsChange) error {
	path := filepath.Join(change.data, journalFile)
	former, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	line, err := json.Marshal(change)
	if err != nil {
		return err
	}
	// A journal whose last line is not ended — cut by an operator — gets its line break back
	// before the new one.
	if len(former) > 0 && former[len(former)-1] != '\n' {
		former = append(former, '\n')
	}
	content := append(former, line...)
	temporary, err := temporaryFile(change.data, journalFile, append(content, '\n'))
	if err != nil {
		return err
	}
	defer os.Remove(temporary)
	if afterJournalTemporary != nil {
		if err := afterJournalTemporary(path, temporary); err != nil {
			return err
		}
	}
	return os.Rename(temporary, path)
}

// changesOf reads the journal next to the database at db and returns the last journalLimit entries
// of the object — the project owner/name, empty for the defaults —, the newest last and without
// the author (Б3), and whether the file was changed outside the panel: true when there is no entry
// or when the version of the file is not the one after the last of them — the file was changed
// outside the panel or the panel has not written it yet, and the page says so (record 006,
// section 5, point 11). A line that does not read as an entry is passed over; a journal that is
// not there or cannot be read has no entry.
func changesOf(db, project, version string) ([]Change, bool) {
	content, err := os.ReadFile(filepath.Join(filepath.Dir(db), journalFile))
	if err != nil {
		return []Change{}, true
	}
	changes := []Change{}
	for _, line := range bytes.Split(content, []byte("\n")) {
		var entry settingsChange
		if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &entry) != nil || entry.Project != project {
			continue
		}
		// The time comes back in UTC, as the entry was written: a time read from JSON carries the
		// location of the host where its offset is zero.
		changes = append(changes, Change{At: entry.At.UTC(), Path: entry.Path, Before: entry.Before,
			After: entry.After, Changed: entry.Changed})
	}
	if len(changes) > journalLimit {
		changes = changes[len(changes)-journalLimit:]
	}
	// The file is the one the panel wrote last only when the last entry names its version.
	return changes, len(changes) == 0 || changes[len(changes)-1].After != version
}
