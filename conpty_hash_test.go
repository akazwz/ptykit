package ptykit

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

// TestBundledHashes checks, on every platform, that the bundled files match the
// hashes in the code and in the documentation.
func TestBundledHashes(t *testing.T) {
	readme, err := os.ReadFile("conpty/README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		path    string
		sources []string
	}{
		{"conpty/amd64/conpty.dll", []string{"conpty_files_windows_amd64.go"}},
		{"conpty/amd64/OpenConsole.exe", []string{"conpty_files_windows_amd64.go"}},
		{"conpty/arm64/conpty.dll", []string{"conpty_files_windows_arm64.go"}},
		{"conpty/arm64/OpenConsole.exe", []string{"conpty_files_windows_amd64.go", "conpty_files_windows_arm64.go"}},
	} {
		b, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		h := hex.EncodeToString(sum[:])
		if !strings.Contains(string(readme), h) {
			t.Errorf("conpty/README.md does not list %s of %s", h, f.path)
		}
		for _, src := range f.sources {
			code, err := os.ReadFile(src)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(code), h) {
				t.Errorf("%s does not contain %s of %s", src, h, f.path)
			}
		}
	}
}
