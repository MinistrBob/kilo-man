package runner

import (
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession/kilosqlite"
)

// OtherStores are the stores of the agents other than Kilo: empty while Kilo is the only agent
// whose sessions are read. A test of the second agent puts the double of its store here and
// takes it back at the end of the test, as with ExecutorAddress: the assembly registers the
// double beside the store of Kilo, and the executor and the command of the export find it
// without any substitution of their own.
var OtherStores []agentsession.Store

// SessionStores assembles the stores of the sessions — the one entry point for the executor and
// for the command of the export in the local mode: neither of them knows an implementation. The
// store of Kilo stands first — kilo-sqlite at path, at its default path when path is empty —,
// the stores of the other agents follow in the order of their registration; the registry asks
// them in this order and names them by the field store of their agents.
func SessionStores(path string) (*agentsession.Registry, error) {
	kilo, err := kilosqlite.New(path)
	if err != nil {
		return nil, err
	}
	return agentsession.NewRegistry(append([]agentsession.Store{kilo}, OtherStores...)...), nil
}
