package backup

import "os"

// SetLink stands in f for the step that links a verified copy into place, until the test ends.
func SetLink(cleanup func(func()), f func(oldname, newname string) error) {
	link = f
	cleanup(func() { link = os.Link })
}
