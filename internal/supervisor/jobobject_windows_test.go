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
	if unsafe.Sizeof(jobObjectExtendedLimitInformation{}) != 144 {
		t.Errorf("jobObjectExtendedLimitInformation = %d Bytes, Windows x64 erwartet 144",
			unsafe.Sizeof(jobObjectExtendedLimitInformation{}))
	}
	if unsafe.Sizeof(jobObjectBasicLimitInformation{}) != 64 {
		t.Errorf("jobObjectBasicLimitInformation = %d Bytes, Windows x64 erwartet 64",
			unsafe.Sizeof(jobObjectBasicLimitInformation{}))
	}
}
