package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// schemaMigrations records the versions of the schema the database stands at.
const schemaMigrations = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version    INTEGER PRIMARY KEY,
	applied_at TEXT NOT NULL
);
`

// migrations are the versioned changes of the schema after the base tables, applied in order
// and recorded in schema_migrations. Version 1 registers the target projects; version 2 keeps
// the inputs of the poll of the ready label with the decision of the last poll; version 3 keeps
// the notices of the wait for a human decision, their delivery events and the decisions;
// version 4 keeps the repeats of an action of an attempt that failed because GitHub was
// unavailable; version 5 gives a notice the cause of the answer that was not taken; version 6
// keeps the closing of the issue of an attempt after its result was confirmed; version 7 keeps
// the exclusive right of one process of the coordinator to act on an attempt; version 8 gives
// the notices and the decisions the version of the defaults of the installation and the fold of
// the effective flags of the project the question was asked and the answer was given under.
var migrations = []struct {
	version int
	apply   func(tx *sql.Tx) error
}{
	{version: 1, apply: func(tx *sql.Tx) error {
		_, err := tx.Exec(projectSchema)
		return err
	}},
	{version: 2, apply: func(tx *sql.Tx) error {
		_, err := tx.Exec(inputSchema)
		return err
	}},
	{version: 3, apply: func(tx *sql.Tx) error {
		_, err := tx.Exec(noticeSchema)
		return err
	}},
	{version: 4, apply: func(tx *sql.Tx) error {
		_, err := tx.Exec(retrySchema)
		return err
	}},
	{version: 5, apply: func(tx *sql.Tx) error {
		// The column is added only where it is missing: a database may carry it without the
		// record of the version, and ADD COLUMN refuses a column that exists.
		var present int
		if err := tx.QueryRow(`SELECT count(*) FROM pragma_table_info('notices') WHERE name = 'refusal'`).
			Scan(&present); err != nil {
			return err
		}
		if present > 0 {
			return nil
		}
		_, err := tx.Exec(`ALTER TABLE notices ADD COLUMN refusal TEXT NOT NULL DEFAULT ''`)
		return err
	}},
	{version: 6, apply: func(tx *sql.Tx) error {
		_, err := tx.Exec(closureSchema)
		return err
	}},
	{version: 7, apply: func(tx *sql.Tx) error {
		_, err := tx.Exec(stepSchema)
		return err
	}},
	{version: 8, apply: func(tx *sql.Tx) error {
		// Every column is added only where it is missing, as in version 5. The empty value is
		// the record of a former version of the program, which knew neither the version of the
		// defaults nor the fold of the flags; the former image keeps writing the tables — it
		// names the columns it knows, and the new ones take their default.
		for _, table := range []string{"notices", "decisions"} {
			for _, column := range []string{"defaults_version", "flags_version"} {
				var present int
				if err := tx.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).
					Scan(&present); err != nil {
					return err
				}
				if present > 0 {
					continue
				}
				if _, err := tx.Exec(fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s TEXT NOT NULL DEFAULT ''", table, column)); err != nil {
					return err
				}
			}
		}
		return nil
	}},
}

// Migration is one recorded version of the schema with the time it was applied.
type Migration struct {
	Version   int
	AppliedAt time.Time
}

// ErrSchema means the database was created by a former schema: it lacks a table or a column
// of the current one. The coordinator of the current version adds them when it opens the
// database; a connection for reading only cannot, so the panel of the owner answers 503 with
// the cause until then.
var ErrSchema = errors.New("база создана прежней схемой")

// referenceSchema is the shape of the schema of this version — the columns of every table —
// taken once from a database the current code creates in memory.
var referenceSchema = sync.OnceValues(func() (map[string][]string, error) {
	db, err := sql.Open("sqlite", "file:kilo-man-schema-reference?mode=memory&cache=shared")
	if err != nil {
		return nil, fmt.Errorf("опорная схема: %w", err)
	}
	defer db.Close()
	// One connection creates the schema and reads its shape: a memory database lives as long
	// as a connection to it is open.
	db.SetMaxOpenConns(1)
	for _, part := range []string{schema, historySchema, metaSchema, snapshotSchema} {
		if _, err := db.Exec(part); err != nil {
			return nil, fmt.Errorf("опорная схема: %w", err)
		}
	}
	if err := migrate(db); err != nil {
		return nil, fmt.Errorf("опорная схема: %w", err)
	}
	shape, err := shapeOf(db)
	if err != nil {
		return nil, fmt.Errorf("опорная схема: %w", err)
	}
	return shape, nil
})

// migrate brings a database of a former schema to the current one: the columns of the final
// M1 schema are added where they are missing, then every versioned change that is not
// recorded yet is applied and recorded. A second opening of the database finds nothing to do.
func migrate(db *sql.DB) error {
	if err := migrateColumns(db); err != nil {
		return err
	}
	if _, err := db.Exec(schemaMigrations); err != nil {
		return fmt.Errorf("таблица миграций: %w", err)
	}
	for _, change := range migrations {
		if err := applyMigration(db, change.version, change.apply); err != nil {
			return err
		}
	}
	return nil
}

// applyMigration brings the database to the version unless it stands there already, and
// records the version together with the change in one transaction. The check of the record
// and the change sit in the same transaction, so two coordinators opening one database at the
// same time apply the change once.
func applyMigration(db *sql.DB, version int, apply func(tx *sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("миграция %d: %w", version, err)
	}
	defer tx.Rollback()
	var recorded int
	if err := tx.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version = ?`, version).Scan(&recorded); err != nil {
		return fmt.Errorf("миграция %d: %w", version, err)
	}
	if recorded > 0 {
		return nil
	}
	if _, err := tx.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
		version, formatTime(now())); err != nil {
		return fmt.Errorf("миграция %d: %w", version, err)
	}
	if err := apply(tx); err != nil {
		return fmt.Errorf("миграция %d: %w", version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("миграция %d: %w", version, err)
	}
	return nil
}

// Migrations returns the recorded versions of the schema in order.
func (s *Store) Migrations(ctx context.Context) ([]Migration, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT version, applied_at FROM schema_migrations ORDER BY version`)
	if err != nil {
		return nil, fmt.Errorf("чтение миграций: %w", err)
	}
	defer rows.Close()
	var applied []Migration
	for rows.Next() {
		var version int
		var at string
		if err := rows.Scan(&version, &at); err != nil {
			return nil, fmt.Errorf("чтение миграций: %w", err)
		}
		when, err := parseTime(at)
		if err != nil {
			return nil, fmt.Errorf("чтение миграций: %w", err)
		}
		applied = append(applied, Migration{Version: version, AppliedAt: when})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение миграций: %w", err)
	}
	return applied, nil
}

// checkSchema reports ErrSchema naming the first table or column the database lacks against
// the schema of this version, or nil when every part is in place.
func checkSchema(db *sql.DB) error {
	reference, err := referenceSchema()
	if err != nil {
		return err
	}
	actual, err := shapeOf(db)
	if err != nil {
		return err
	}
	tables := make([]string, 0, len(reference))
	for table := range reference {
		tables = append(tables, table)
	}
	slices.Sort(tables)
	for _, table := range tables {
		columns, present := actual[table]
		if !present {
			return fmt.Errorf("%w: нет таблицы %s", ErrSchema, table)
		}
		for _, column := range reference[table] {
			if !slices.Contains(columns, column) {
				return fmt.Errorf("%w: нет столбца %s.%s", ErrSchema, table, column)
			}
		}
	}
	return nil
}

// shapeOf returns the columns of every table of the database, in the order of their
// definition, by the name of the table.
func shapeOf(db *sql.DB) (map[string][]string, error) {
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("состояние схемы: %w", err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			rows.Close()
			return nil, fmt.Errorf("состояние схемы: %w", err)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("состояние схемы: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("состояние схемы: %w", err)
	}
	shape := make(map[string][]string, len(tables))
	for _, table := range tables {
		columns, err := db.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
		if err != nil {
			return nil, fmt.Errorf("состояние схемы: %w", err)
		}
		for columns.Next() {
			var column string
			if err := columns.Scan(&column); err != nil {
				columns.Close()
				return nil, fmt.Errorf("состояние схемы: %w", err)
			}
			shape[table] = append(shape[table], column)
		}
		if err := columns.Err(); err != nil {
			columns.Close()
			return nil, fmt.Errorf("состояние схемы: %w", err)
		}
		if err := columns.Close(); err != nil {
			return nil, fmt.Errorf("состояние схемы: %w", err)
		}
	}
	return shape, nil
}
