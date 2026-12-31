//go:build windows

package gui

// newPlatformDriver waehlt unter Windows den Win32-Treiber.
func newPlatformDriver() (Driver, error) {
	return NewWin32()
}
