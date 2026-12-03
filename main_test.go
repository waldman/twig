package main

import "testing"

func TestRun_versionRejectsArguments(t *testing.T) {
	for _, cmd := range []string{"version", "--version"} {
		err := run([]string{cmd, "extra"})
		if err == nil || err.Error() != cmd+" takes no arguments" {
			t.Errorf("%s extra: got %v", cmd, err)
		}
	}
}
