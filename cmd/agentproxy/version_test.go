package main

import (
	"strings"
	"testing"
)

func TestVersionString(t *testing.T) {
	if !strings.HasPrefix(versionString(), "agentproxy ") {
		t.Fatal(versionString())
	}
	for _, a := range []string{"version", "--version"} {
		if err := run([]string{a}); err != nil {
			t.Fatal(err)
		}
	}
}
