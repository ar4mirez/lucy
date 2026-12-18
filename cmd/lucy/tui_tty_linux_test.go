package main

import (
	"os"
	"testing"

	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"
)

// The oracle is Bubble Tea's own condition: it moves the cursor with tabs only while TABDLY is TAB0.
func TestTUINoHardTabs(t *testing.T) {
	f, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skip(err)
	}
	defer f.Close()
	delay := func() uint32 {
		s, err := term.GetState(f.Fd())
		if err != nil {
			t.Fatal(err)
		}
		return s.Oflag & unix.TABDLY
	}
	was := delay()
	restore := noHardTabs(f.Fd())
	if got := delay(); got == unix.TAB0 {
		t.Errorf("tab delay %#x leaves hard tabs on", got)
	}
	restore()
	if got := delay(); got != was {
		t.Errorf("tab delay %#x after restore, was %#x", got, was)
	}
}
