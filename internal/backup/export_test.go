package backup

import "os"

// SetLink stands in f for the step that links a verified copy into place, until the test ends.
func SetLink(cleanup func(func()), f func(oldname, newname string) error) {
	link = f
	cleanup(func() { link = os.Link })
}

// SetCreateTemp stands in f for creating the temporary copy, until the test ends.
func SetCreateTemp(cleanup func(func()), f func(dir, pattern string) (*os.File, error)) {
	createTemp = f
	cleanup(func() { createTemp = os.CreateTemp })
}

// SetFileOwner stands in f for the owner of a file, until the test ends.
func SetFileOwner(cleanup func(func()), f func(os.FileInfo) int) {
	old := fileOwner
	fileOwner = f
	cleanup(func() { fileOwner = old })
}
