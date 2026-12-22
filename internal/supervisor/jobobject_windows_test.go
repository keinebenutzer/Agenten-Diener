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
	if unsafe.Sizeof(jobObjectExtendedLimitInformation{}) != 120 {
		t.Errorf("jobObjectExtendedLimitInformation = %d Bytes, Windows erwartet 120 (x64)",
			unsafe.Sizeof(jobObjectExtendedLimitInformation{}))
	}
	if unsafe.Sizeof(jobObjectBasicLimitInformation{}) != 40 {
		t.Errorf("jobObjectBasicLimitInformation = %d Bytes, Windows erwartet 40 (x64)",
			unsafe.Sizeof(jobObjectBasicLimitInformation{}))
	}
}
