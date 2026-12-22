package main

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The Compose example may only use flags that wisp serve has.
func TestComposeExampleFlagsExist(t *testing.T) {
	b, err := os.ReadFile("../../deploy/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var usage bytes.Buffer
	if err := serveCmd(t.Context(), []string{"-h"}, &usage); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("serve -h: %v", err)
	}
	flags := regexp.MustCompile(`(?m)^\s*- ["']?--([a-z0-9_-]+)`).FindAllSubmatch(b, -1)
	if len(flags) < 5 {
		t.Fatalf("found %d flags in the example's command", len(flags))
	}
	for _, f := range flags {
		if name := string(f[1]); !strings.Contains(usage.String(), "\n  -"+name+" ") && !strings.Contains(usage.String(), "\n  -"+name+"\n") {
			t.Errorf("deploy/compose.yaml uses --%s, which wisp serve doesn't have", name)
		}
	}
}
