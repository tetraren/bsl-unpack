package importer

import (
	"errors"
	"testing"
)

func TestCompare(t *testing.T) {
	a, b, c := State{true, "old"}, State{true, "incoming"}, State{true, "edit"}
	none := State{}
	for _, tc := range []struct {
		name             string
		cache            bool
		base, trusted    *State
		incoming, actual State
		want             Decision
		reads            int
	}{
		{"fast repeat", true, &a, &a, a, c, Unchanged, 0},
		{"clean reads stale cache", false, &a, &a, b, c, Conflict, 1},
		{"empty database existing file", true, nil, nil, b, c, Conflict, 1},
		{"empty database same bytes", false, nil, nil, b, b, Unchanged, 1},
		{"new file", true, nil, nil, b, none, Create, 1},
		{"replace after disk check", true, &a, &a, b, a, Replace, 1},
		{"editor changed only", true, &a, &c, a, c, KeepLocal, 1},
		{"delete owned", true, &a, &a, none, a, Remove, 1},
		{"delete local edit", true, &a, &a, none, c, Conflict, 1},
		{"preserve unowned", false, nil, nil, none, c, KeepLocal, 1},
		{"local deletion and incoming edit", false, &a, nil, b, none, Conflict, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			res, err := Compare(tc.cache, tc.base, tc.incoming, tc.trusted, func() (State, error) { reads++; return tc.actual, nil })
			if err != nil || res.Decision != tc.want || reads != tc.reads {
				t.Fatalf("%+v, reads=%d, %v", res, reads, err)
			}
		})
	}
	sentinel := errors.New("disk unavailable")
	if _, err := Compare(true, &a, b, nil, func() (State, error) { return State{}, sentinel }); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
}
