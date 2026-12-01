package launch

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// askLog records what the question does, in order.
type askLog struct {
	events   []string
	writeErr error
	flushErr error
	line     string
}

func (l *askLog) Write(b []byte) (int, error) {
	l.events = append(l.events, "write "+string(b))
	if l.writeErr != nil {
		return 0, l.writeErr
	}
	return len(b), nil
}

func (l *askLog) term(onRead func()) askTerm {
	return askTerm{
		lineMode: func() bool { return true },
		flush: func() error {
			l.events = append(l.events, "flush")
			return l.flushErr
		},
		read: func() (string, error) {
			l.events = append(l.events, "read")
			if onRead != nil {
				onRead()
			}
			return l.line, nil
		},
		pending: func() (int, error) { return 0, nil },
	}
}

// N2: the question is written first, then the input queued so far is
// discarded, then a line is read: an Enter pressed before the question was
// fully out is discarded, never counted.
func TestAskWritesTheQuestionThenDiscardsThenReads(t *testing.T) {
	l := &askLog{line: "\n"}
	if !ask(l.term(nil), make(chan os.Signal, 1), l, "Q? ") {
		t.Fatalf("a plain Enter was not taken: %q", l.events)
	}
	want := []string{"write " + pasteOn + "Q? ", "flush", "read", "write " + pasteOff}
	if !slices.Equal(l.events, want) {
		t.Fatalf("events %q; want %q", l.events, want)
	}
}

// N2: a question that could not be written, or a queue that could not be
// discarded, is a cancel, and nothing is read.
func TestAskCancelsWhenTheQuestionOrTheDiscardFails(t *testing.T) {
	for name, l := range map[string]*askLog{
		"the question not written": {line: "\n", writeErr: errors.New("write failed")},
		"the queue not discarded":  {line: "\n", flushErr: errors.New("flush failed")},
	} {
		if ask(l.term(nil), make(chan os.Signal, 1), l, "Q? ") {
			t.Errorf("%s: taken as Enter", name)
		}
		if slices.Contains(l.events, "read") {
			t.Errorf("%s: a line was read: %q", name, l.events)
		}
		if last := l.events[len(l.events)-1]; !strings.HasSuffix(last, pasteOff) {
			t.Errorf("%s: bracketed paste left on: %q", name, l.events)
		}
	}
}

// N4: a Ctrl-C already pending when the empty line was read wins: the line
// is not taken as Enter. Both are ready when the wait looks at them, where a
// select alone would pick either.
func TestAPendingInterruptWinsOverTheLine(t *testing.T) {
	for range 200 {
		got, sig := make(chan bool, 1), make(chan os.Signal, 1)
		got <- true
		sig <- os.Interrupt
		if answered(got, sig) {
			t.Fatal("an empty line read with Ctrl-C pending was taken as Enter")
		}
	}
	got := make(chan bool, 1)
	got <- true
	if !answered(got, make(chan os.Signal, 1)) {
		t.Fatal("a plain Enter with no Ctrl-C was not taken")
	}
}
