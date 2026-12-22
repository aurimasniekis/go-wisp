package main

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// The Dockerfiles in deploy/ add Claude Code to the published images: they
// pin what the images' own Dockerfiles pin.
func TestDeployPinsClaudeCodeAsTheImagesDo(t *testing.T) {
	pin := regexp.MustCompile(`CLAUDE_CODE_VERSION=[0-9.]+|(?:sha256:|CLAUDE_CODE_SHA256=)[0-9a-f]{64} \\\n  https://downloads|CLAUDE_CODE_SHA256=[0-9a-f]{64}|linux-[a-z0-9-]+/claude`)
	pins := func(t *testing.T, path string) []string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		p := pin.FindAllString(string(b), -1)
		if len(p) < 3 {
			t.Fatalf("%s: no Claude Code pin found: %q", path, p)
		}
		return p
	}
	for image, deploy := range map[string]string{
		"../../Dockerfile":              "../../deploy/wisp.Dockerfile",
		"../../docker/brain.Dockerfile": "../../deploy/brain.Dockerfile",
	} {
		t.Run(deploy, func(t *testing.T) {
			if want, got := pins(t, image), pins(t, deploy); !slices.Equal(want, got) {
				t.Errorf("%s pins %q, %s pins %q", deploy, got, image, want)
			}
		})
	}
}
