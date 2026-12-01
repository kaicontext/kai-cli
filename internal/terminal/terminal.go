// Package terminal tells whether output goes to an interactive terminal.
package terminal

import (
	"os"

	"github.com/mattn/go-isatty"
)

// IsInteractive reports whether f is a terminal that honours escape codes:
// colour, and redrawing a line in place. A pipe or a file isn't one, and
// neither is a TERM=dumb terminal (Emacs shell, some CI runners).
func IsInteractive(f *os.File) bool {
	fd := f.Fd()
	isTerminal := isatty.IsTerminal(fd) || isatty.IsCygwinTerminal(fd)
	return isInteractive(os.Getenv("TERM"), isTerminal)
}

// isInteractive is the decision IsInteractive makes, given the TERM
// variable and whether the file is a terminal.
func isInteractive(term string, isTerminal bool) bool {
	return isTerminal && term != "dumb"
}
