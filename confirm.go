package main

import (
	"fmt"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
)

// choiceInterrupted means the prompt was stopped by a signal, not dismissed.
// A dismissed prompt means the run was declined; an interrupted one means it
// never started, which is the interrupt exit status.
const choiceInterrupted = -2

// confirmChoice owns a screen for the lifetime of one question. Callers only
// reach it on a terminal, so a missing screen means there is nothing to ask.
// A signal during the prompt cancels it and restores the terminal before the
// caller decides what status to return. The lines are asked for on every draw,
// so a message that depends on the terminal height follows a resize.
func confirmChoice(out *os.File, c *colors, title string, lines func(rows int) []string, buttons []string, interrupted *atomic.Bool) int {
	rows, cols := terminalSize(out)
	sc := NewScreen(out, rows, cols)

	// Signals are handled before the screen is claimed and until after it is
	// handed back, so no keystroke or signal is lost between those points.
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, syscall.SIGINT, syscall.SIGTERM)
	sc.Enter()
	cancel := make(chan struct{})
	quit := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-sigc:
			if interrupted != nil {
				interrupted.Store(true)
			}
			close(cancel)
		case <-quit:
		}
	}()

	choice := askModalCustom(sc, buttons, 0, func(sel int) []string {
		return modalRows(sc.rows, sc.cols, c, title, lines(sc.rows), buttons, sel)
	}, false, cancel)
	close(quit)
	<-done
	sc.Leave()
	signal.Stop(sigc)
	for {
		select {
		case <-sigc:
			if interrupted != nil {
				interrupted.Store(true)
			}
		default:
			return choice
		}
	}
}

// foldPair is one nested root and the root whose walk already covers it.
type foldPair struct{ keep, drop string }

// foldLines lists the folds that fit a terminal of this many rows, as whole
// pairs, and counts the rest first where clipping cannot hide it.
func foldLines(folds []foldPair, rows int) []string {
	room := rows - 4 // the modal's own rows
	shown := len(folds)
	var lines []string
	if 2*shown > room {
		shown = maxInt((room-1)/2, 0)
		lines = append(lines, fmt.Sprintf("... and %d more folds", len(folds)-shown))
	}
	for _, f := range folds[:shown] {
		lines = append(lines, "keep   "+displayPath(f.keep), "drop   "+displayPath(f.drop))
	}
	return lines
}
