package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
)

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
	for _, part := range []string{schema, historySchema, metaSchema} {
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
