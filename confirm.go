package main

import (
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
// caller decides what status to return.
func confirmChoice(out *os.File, c *colors, title string, lines []string, buttons []string, interrupted *atomic.Bool) int {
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

	choice := askModalCancel(sc, c, title, lines, buttons, cancel)
	close(quit)
	<-done
	for {
		select {
		case <-sigc:
			if interrupted != nil {
				interrupted.Store(true)
			}
		default:
			sc.Leave()
			signal.Stop(sigc)
			return choice
		}
	}
}
