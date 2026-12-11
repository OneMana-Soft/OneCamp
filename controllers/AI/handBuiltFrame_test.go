package controllers

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// No stream builds a frame's JSON by hand. A format verb inside a literal
// that starts a data frame with an object ("data: {\"content\": \"%s\"}") is
// how the doc and Ask AI streams lost every chunk with a backslash or a tab
// in it. A frame goes through helpers.WriteSSEFrame, which marshals the whole
// payload.
func TestNoStreamBuildsAFrameByHand(t *testing.T) {
	handBuilt := regexp.MustCompile(`"data: \{(\\.|[^"\\\n])*%`)
	root := ".."
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(src), "\n") {
			if handBuilt.MatchString(line) {
				t.Errorf("%s:%d builds an SSE frame by hand; write it with helpers.WriteSSEFrame: %s", path, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
