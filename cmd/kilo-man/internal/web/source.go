package web

import (
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// Source opens the stored state of the coordinator for reading. The panel keeps no connection
// between requests: a request opens the database, reads what its page needs and closes it. A
// storage that cannot be opened — the file is not there yet, the coordinator of the current
// version has not brought the schema to the current one, or the files of the WAL log cannot
// be opened on a read-only directory — costs one answer of 503 with the cause, and the next
// request tries again. So the service outlives a stopped coordinator and a database that
// appears later.
type Source struct {
	path string
}

// NewSource returns the source of the database at path.
func NewSource(path string) *Source {
	return &Source{path: path}
}

// Available reports why the database cannot be opened for reading now, or nil when it can.
func (s *Source) Available() error {
	st, err := store.OpenReadonly(s.path)
	if err != nil {
		return err
	}
	return st.Close()
}

// read performs the query with the database opened for reading only.
func (s *Source) read(query func(*store.Store) error) error {
	st, err := store.OpenReadonly(s.path)
	if err != nil {
		return err
	}
	defer st.Close()
	return query(st)
}
