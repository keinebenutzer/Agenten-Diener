package supervisor

import "testing"

// TestCleanupStatusRegel pflueckt die verified-Semantik des
// jobobject-Backends (Spec 2c): Handle-Close killt per Definition;
// verified gilt nur, Close-vollzug UND toter Root. Ein lebender Root
// nach Close = Failed (Survivor). Naheliegendste production-Aenderung,
// die diesen Test brechen laesst: Close allein auf Verified zu heben.
func TestCleanupStatusRegel(t *testing.T) {
	cases := []struct {
		name         string
		handleClosed bool
		rootAlive    bool
		want         CleanupStatus
	}{
		{"close vollzogen, root tot -> verified", true, false, Verified},
		{"close vollzogen, root lebt -> failed", true, true, Failed},
		{"close ausstehend, root tot -> unverified", false, false, Unverified},
		{"close ausstehend, root lebt -> failed", false, true, Failed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := cleanupStatus(4711, tc.handleClosed, tc.rootAlive)
			if got != tc.want {
				t.Errorf("cleanupStatus(handleClosed=%v, rootAlive=%v) = %q, erwartet %q",
					tc.handleClosed, tc.rootAlive, got, tc.want)
			}
		})
	}
}

// TestQuoteArg pflueckt die CommandLineToArgvW-Maskierung: ein Job-argv
// mit Leerzeichen/Quotes/Backslashes muss auf der Windows-Kommando-
// zeile exakt so ankommen, wie es der Diener meint.
func TestQuoteArg(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"einfach", "einfach"},
		{"mit leer", `"mit leer"`},
		{"", `""`},
		{`say "hi"`, `"say \"hi\""`},
		{`say "hi" du`, `"say \"hi\" du"`},
		{`a"b c`, `"a\"b c"`},
		{`c:\pfad mit\`, `"c:\pfad mit\\"`},
		{`x\"y z`, `"x\\\"y z"`},
		{`back\slash arg`, `"back\slash arg"`},
	}
	for _, tc := range cases {
		if got := quoteArg(tc.in); got != tc.want {
			t.Errorf("quoteArg(%q) = %q, erwartet %q", tc.in, got, tc.want)
		}
	}
}
