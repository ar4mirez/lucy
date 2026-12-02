//go:build !unix

package runner

// containerHelper is the container path's test helper, which needs a Unix host.
func containerHelper() bool { return false }
