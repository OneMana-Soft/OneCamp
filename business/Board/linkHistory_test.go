package business

import (
	"context"
	"errors"
	"testing"

	"github.com/akashc777/OneCamp/helpers"
	dgraphStruct "github.com/akashc777/OneCamp/models/dgraph"
	"github.com/google/uuid"
)

// A board's link history reads the board as ReadableBoard does: an id that
// isn't a uuid, a board the graph hasn't got, one that answers as another
// board and a private one the person isn't on are all no board (the board's
// 404); a reader who doesn't manage it is ErrNotManager (a 403); the graph's
// own failure stays its own (a 503), never "no board".
func TestLinkHistoryReadsTheBoardAsItsReadersDo(t *testing.T) {
	old := readBasicBoard
	t.Cleanup(func() { readBasicBoard = old })
	asked, other := uuid.NewString(), uuid.NewString()
	private, open := true, false
	down := errors.New("dgraph is down")
	var answer *dgraphStruct.DgraphBoard
	var answerErr error
	reads := 0
	readBasicBoard = func(context.Context, string, string) (*dgraphStruct.DgraphBoard, error) {
		reads++
		return answer, answerErr
	}
	for _, c := range []struct {
		name    string
		id      string
		board   *dgraphStruct.DgraphBoard
		err     error
		want    error
		readsIt bool
	}{
		{"a Dgraph uid is no board's uuid", "0x1a", nil, nil, helpers.ErrNotFound, false},
		{"the graph hasn't got it", asked, nil, helpers.ErrNotFound, helpers.ErrNotFound, true},
		{"it answers as another board", asked, &dgraphStruct.DgraphBoard{Uuid: other, IsPrivate: &open}, nil, helpers.ErrNotFound, true},
		{"a private board the person isn't on", asked, &dgraphStruct.DgraphBoard{Uuid: asked, IsPrivate: &private}, nil, helpers.ErrNotFound, true},
		{"a reader who doesn't manage it", asked, &dgraphStruct.DgraphBoard{Uuid: asked, IsPrivate: &open}, nil, ErrNotManager, true},
		{"the graph's own error", asked, nil, down, down, true},
	} {
		answer, answerErr, reads = c.board, c.err, 0
		rows, err := LinkHistory(context.Background(), c.id, "0x9", "person")
		if !errors.Is(err, c.want) || rows != nil {
			t.Errorf("%s: %v, %v; want %v", c.name, rows, err, c.want)
		}
		if (reads > 0) != c.readsIt {
			t.Errorf("%s: read the graph %d times", c.name, reads)
		}
	}
}
