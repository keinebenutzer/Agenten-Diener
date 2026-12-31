//go:build linux

package gui

// newPlatformDriver waehlt unter Linux den X11-Treiber.
func newPlatformDriver() (Driver, error) {
	return NewX11()
}
