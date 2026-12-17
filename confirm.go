package main

import "os"

// confirmChoice owns a screen for the lifetime of one question. Callers only
// reach it on a terminal, so a missing screen means there is nothing to ask.
func confirmChoice(out *os.File, c *colors, title string, lines []string, buttons []string) int {
	rows, cols := terminalSize(out)
	sc := NewScreen(out, rows, cols)
	sc.Enter()
	defer sc.Leave()
	return askModal(sc, c, title, lines, buttons)
}
