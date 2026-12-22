//go:build windows

package main

// maybeSelfShim: Der Selbst-Shim ist ein cgroup2-Mechanismus und
// existiert auf Windows nicht — ein Argument "shim" faellt dort in die
// normale Unterbefehl-Verarbeitung und wird dort laut abgewiesen.
func maybeSelfShim(args []string) (int, bool) {
	return 0, false
}
