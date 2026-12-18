package main

import (
	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"
)

// noHardTabs stops Bubble Tea's renderer writing tabs to move the cursor, which a terminal or a
// multiplexer can keep as tabs in the screen's text and so break the pane borders and the columns.
// The renderer has no option for it: it uses tabs only while the tty's tab delay is TAB0, so fd is
// set to expand tabs until restore. It does nothing when fd is not a terminal.
func noHardTabs(fd uintptr) (restore func()) {
	old, err := term.GetState(fd)
	if err != nil {
		return func() {}
	}
	s := *old
	s.Oflag |= unix.TAB3
	if err := term.Restore(fd, &s); err != nil {
		return func() {}
	}
	return func() { _ = term.Restore(fd, old) }
}
