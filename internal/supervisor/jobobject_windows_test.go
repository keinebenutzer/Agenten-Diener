//go:build windows

package supervisor

import (
	"testing"
	"unsafe"
)


// TestJobStructSizePin: die Win32-Structuren muessen bytegenau der
// Windows-Definition entsprechen — die Groesse geht als cbJobInformation
// an SetInformationJobObject; Abweichung = ERROR_BAD_LENGTH.
func TestJobStructSizePin(t *testing.T) {
	if unsafe.Sizeof(jobObjectExtendedLimitInformation{}) != 128 {
		t.Errorf("jobObjectExtendedLimitInformation = %d Bytes, Windows erwartet 128 (x64)",
			unsafe.Sizeof(jobObjectExtendedLimitInformation{}))
	}
	if unsafe.Sizeof(jobObjectBasicLimitInformation{}) != 48 {
		t.Errorf("jobObjectBasicLimitInformation = %d Bytes, Windows erwartet 48 (x64)",
			unsafe.Sizeof(jobObjectBasicLimitInformation{}))
	}
}
