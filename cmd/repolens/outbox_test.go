package main

import (
	"context"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// stuckProgram never accepts a message until released.
type stuckProgram struct{ release chan struct{} }

func (s stuckProgram) Send(tea.Msg) { <-s.release }

// A sender whose context ends stops waiting for a program that is not
// reading (a retiring worktree must not stall its repository loop), and
// close joins the dispatcher.
func TestOutboxSendHonoursContext(t *testing.T) {
	p := stuckProgram{release: make(chan struct{})}
	o := newOutbox()
	o.attach(p)
	o.send(context.Background(), "first") // taken by the dispatcher, which blocks in Send
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		o.send(ctx, "second")
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("send ignored its cancelled context")
	}
	close(p.release)
	o.close()
}
