// Package kilosqlite is the store of the sessions of Kilo: the SQLite database kilo.db in the
// data directory of the user of the executor. The database is opened for reading only, for the
// time of one request, and only the tables session, message and part are read — only the rows of
// the session of the call. The composition of the tables and the fields of the database of Kilo
// is known to this package alone.
package kilosqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
)

// Names of the agent and of its store.
const (
	AgentName = "kilo"
	StoreName = "kilo-sqlite"
)

// agent is what the store of Kilo answers: it keeps the reasoning of the model.
var agent = agentsession.Agent{Name: AgentName, Store: StoreName, Reasons: true}

// Store reads the sessions of Kilo from the database at its path.
type Store struct {
	path string
}

// New returns the store of the database at path — kilo.db in the data directory of the user of
// the executor. An empty path is the default one, DefaultPath.
func New(path string) (*Store, error) {
	if path == "" {
		var err error
		if path, err = DefaultPath(); err != nil {
			return nil, err
		}
	}
	return &Store{path: path}, nil
}

// DefaultPath returns kilo.db in the data directory of the user: XDG_DATA_HOME, when it is set,
// else .local/share under the home directory — /home/kilo/.local/share/kilo/kilo.db in the
// container of the executor.
func DefaultPath() (string, error) {
	if dir := os.Getenv("XDG_DATA_HOME"); dir != "" {
		return filepath.Join(dir, "kilo", "kilo.db"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("каталог данных Kilo: %w", err)
	}
	return filepath.Join(home, ".local", "share", "kilo", "kilo.db"), nil
}

// Agent names the agent and its store.
func (s *Store) Agent() agentsession.Agent {
	return agent
}

// Session returns the entries the session ref.ID wrote inside the window of the call — both ends
// included, the times compared in UTC —, or ErrNotInStore when the database has no such session.
// A message belongs to the window by the time of the message; a message without a time belongs
// to the window, and its entries go without a time of their own. The messages outside the window
// are counted in Outside by messages. An entry takes the time of its part, without it the time of
// its message, without it none. The database is opened for reading only for the time of the
// request: the agent may write at the same time. A database that cannot be read is an error of
// the unavailable store; one that is not in the known format is an error of the unknown format;
// a part of an unknown type or a record without an expected field is counted and named in the
// warnings, not an error.
func (s *Store) Session(ctx context.Context, ref agentsession.Ref) (agentsession.Session, error) {
	db, err := open(ctx, s.path)
	if err != nil {
		return agentsession.Session{}, err
	}
	defer db.Close()
	if err := checkFormat(ctx, db, ref.ID); err != nil {
		return agentsession.Session{}, err
	}
	found, err := hasSession(ctx, db, ref.ID)
	if err != nil {
		return agentsession.Session{}, err
	}
	if !found {
		return agentsession.Session{}, fmt.Errorf("сессия %s: %w", ref.ID, agentsession.ErrNotInStore)
	}
	messages, err := readMessages(ctx, db, ref.ID)
	if err != nil {
		return agentsession.Session{}, err
	}
	parts, err := readParts(ctx, db, ref.ID)
	if err != nil {
		return agentsession.Session{}, err
	}
	from, to := ref.From.UTC(), ref.To.UTC()
	session := agentsession.Session{Entries: []agentsession.Entry{}}
	untimed := 0
	counts := map[string]int{}
	for _, m := range messages {
		if m.at == nil {
			untimed++
		} else if m.at.Before(from) {
			session.Outside.Before++
			continue
		} else if m.at.After(to) {
			session.Outside.After++
			continue
		}
		entries, other := m.entries(parts[m.id])
		session.Entries = append(session.Entries, entries...)
		session.Other += other
		for warning, n := range m.warnings {
			counts[warning] += n
		}
	}
	if untimed > 0 {
		counts["сообщение без времени"] = untimed
	}
	session.Warnings = warned(counts)
	return session, nil
}

// open opens the database for reading only: the file is not created, every write fails, and a
// busy database is waited for no longer than five seconds. A database that cannot be opened is
// an error of the unavailable store, naming the store and the path.
func open(ctx context.Context, path string) (*sql.DB, error) {
	if path == "" {
		return nil, unavailable(path, errors.New("путь к базе пуст"))
	}
	dsn := "file:" + url.PathEscape(path) + "?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, unavailable(path, err)
	}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, unavailable(path, err)
	}
	return db, nil
}

// unavailable returns the error of a store that cannot be read.
func unavailable(path string, cause error) error {
	return fmt.Errorf("хранилище %s недоступно: %s: %w: %v", StoreName, path, agentsession.ErrStoreUnavailable,
		cause)
}

// readError returns the error of a read that failed after the format was verified.
func readError(what string, err error) error {
	return fmt.Errorf("хранилище %s: %w: чтение %s: %v", StoreName, agentsession.ErrStoreUnavailable, what, err)
}

// unknownFormat returns the error of a store that is not in the known format; expected is the
// phrase of what was expected to be read — «ожидалась таблица part» —, found what was.
func unknownFormat(expected, found string) error {
	return fmt.Errorf("хранилище %s: %w: %s, найдено %s", StoreName, agentsession.ErrUnknownFormat, expected, found)
}

// tables are the tables the store reads with the fields it needs of each; session.parent_id is
// among them: it keeps the child sessions of a session.
var tables = []struct{ name, fields string }{
	{"session", "id parent_id"},
	{"message", "id session_id time_created data"},
	{"part", "id message_id session_id time_created data"},
}

// checkFormat verifies, before anything is read, that the tables and the fields the store needs
// are read — session.parent_id among them — and that data of the parts of the session parses as
// JSON. A statement that fails is no format: the database is locked or cannot be read.
func checkFormat(ctx context.Context, db *sql.DB, session string) error {
	for _, table := range tables {
		if err := checkTable(ctx, db, table.name, strings.Fields(table.fields)); err != nil {
			return err
		}
	}
	rows, err := db.QueryContext(ctx, `SELECT id, data FROM part WHERE session_id = ? ORDER BY rowid`, session)
	if err != nil {
		return readError("частей", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, data string
		if err := rows.Scan(&id, &data); err != nil {
			return readError("частей", err)
		}
		if !json.Valid([]byte(data)) {
			return unknownFormat("ожидался JSON в data части "+id, found(data))
		}
	}
	if err := rows.Err(); err != nil {
		return readError("частей", err)
	}
	return nil
}

// checkTable verifies that the table is read with every field of fields.
func checkTable(ctx context.Context, db *sql.DB, table string, fields []string) error {
	rows, err := db.QueryContext(ctx, `SELECT name FROM pragma_table_info('`+table+`')`)
	if err != nil {
		return readError("столбцов таблицы "+table, err)
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return readError("столбцов таблицы "+table, err)
		}
		found = append(found, name)
	}
	if err := rows.Err(); err != nil {
		return readError("столбцов таблицы "+table, err)
	}
	if len(found) == 0 {
		return unknownFormat("ожидалась таблица "+table, "пусто: таблицы нет")
	}
	for _, field := range fields {
		if !contains(found, field) {
			return unknownFormat("ожидался столбец "+field+" таблицы "+table, "столбцы "+strings.Join(found, ", "))
		}
	}
	return nil
}

// hasSession reports whether the database has the session.
func hasSession(ctx context.Context, db *sql.DB, session string) (bool, error) {
	var id string
	err := db.QueryRowContext(ctx, `SELECT id FROM session WHERE id = ?`, session).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, readError("сессии "+session, err)
	}
	return true, nil
}

// readMessages returns the messages of the session in the order of the store: by time, a
// message without a time — by the order of storage.
func readMessages(ctx context.Context, db *sql.DB, session string) ([]message, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, time_created, data FROM message WHERE session_id = ? ORDER BY time_created, rowid`, session)
	if err != nil {
		return nil, readError("сообщений", err)
	}
	defer rows.Close()
	var messages []message
	for rows.Next() {
		var (
			id, data string
			created  int64
		)
		if err := rows.Scan(&id, &created, &data); err != nil {
			return nil, readError("сообщений", err)
		}
		m, err := parseMessage(id, data)
		if err != nil {
			return nil, err
		}
		if created != 0 {
			at := time.UnixMilli(created).UTC()
			m.at = &at
		}
		messages = append(messages, m)
	}
	return messages, rows.Err()
}

// readParts returns the parts of the session by the message they belong to, each in its order —
// the order of storage. Only the rows of the session are read.
func readParts(ctx context.Context, db *sql.DB, session string) (map[string][]part, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, message_id, time_created, data FROM part WHERE session_id = ? ORDER BY rowid`, session)
	if err != nil {
		return nil, readError("частей", err)
	}
	defer rows.Close()
	parts := map[string][]part{}
	for rows.Next() {
		var (
			id, owner, data string
			created         int64
		)
		if err := rows.Scan(&id, &owner, &created, &data); err != nil {
			return nil, readError("частей", err)
		}
		p, err := parsePart(id, data)
		if err != nil {
			return nil, err
		}
		if created != 0 {
			at := time.UnixMilli(created).UTC()
			p.at = &at
		}
		parts[owner] = append(parts[owner], p)
	}
	return parts, rows.Err()
}

// found returns what a value looks like, shortly: a short quoted text, or «пусто».
func found(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "пусто"
	}
	if len(value) > 60 {
		value = value[:60] + "…"
	}
	return strconv.Quote(value)
}

// warned returns the warnings of a count by key: `key: n`, in the order of the keys.
func warned(counts map[string]int) []string {
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	warnings := make([]string, 0, len(keys))
	for _, key := range keys {
		warnings = append(warnings, fmt.Sprintf("%s: %d", key, counts[key]))
	}
	return warnings
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
