// Package importer compares a decoded project file with the working tree.
// It returns decisions only. Ownership, disk installation and Hub receipts have separate lifetimes.
package importer

import (
	"errors"
	"fmt"
	"io/fs"
)

type State struct {
	Present bool
	SHA256  string
}

type Decision uint8

const (
	Unchanged Decision = iota
	KeepLocal
	Create
	Replace
	Remove
	Conflict
)

type Comparison struct {
	Decision  Decision
	Local     State
	FromCache bool
}

// Compare accepts a nil base for a path never installed by an import. An
// absent incoming state represents deletion from the decoded manifest.
func Compare(useCache bool, base *State, incoming State, trusted *State, observe func() (State, error)) (Comparison, error) {
	if useCache && trusted != nil && trusted.Present && incoming == *trusted {
		return Comparison{Unchanged, *trusted, true}, nil
	}
	local, err := observe()
	if errors.Is(err, fs.ErrNotExist) {
		local = State{}
	} else if err != nil {
		return Comparison{}, fmt.Errorf("проверка рабочего файла: %w", err)
	}
	result := Comparison{Local: local}
	switch {
	case local == incoming:
		result.Decision = Unchanged
	case base == nil && !incoming.Present:
		result.Decision = KeepLocal
	case base != nil && incoming == *base:
		// Only the editor changed this path.
		result.Decision = KeepLocal
	case base != nil && local != *base || base == nil && local.Present:
		result.Decision = Conflict
	case !incoming.Present:
		result.Decision = Remove
	case !local.Present:
		result.Decision = Create
	default:
		result.Decision = Replace
	}
	return result, nil
}
