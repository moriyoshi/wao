package wasm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type specScript struct {
	Commands []struct {
		Type       string `json:"type"`
		Line       int    `json:"line"`
		Filename   string `json:"filename"`
		ModuleType string `json:"module_type"`
		Text       string `json:"text"`
	} `json:"commands"`
}

func check(data []byte) error {
	m, err := Decode(data)
	if err != nil {
		return err
	}
	return m.Validate()
}

// TestSpecSuite checks that every module the specification accepts validates
// and every binary module it rejects is rejected. Text-format malformed cases
// have no binary to read.
func TestSpecSuite(t *testing.T) {
	// v1 is excluded: the 1.0 suite rejects features this validator accepts.
	scripts, err := filepath.Glob("../testdata/spec/v2/*.json")
	if err != nil || len(scripts) == 0 {
		t.Fatalf("no spec scripts: %v", err)
	}
	tail, err := filepath.Glob("../testdata/spec/tail-call/*.json")
	if err != nil {
		t.Fatal(err)
	}
	scripts = append(scripts, tail...)
	var accepted, rejected, skippedText int
	var failures []string
	for _, path := range scripts {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var script specScript
		if err := json.Unmarshal(raw, &script); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		dir, name := filepath.Dir(path), filepath.Base(path)
		for _, c := range script.Commands {
			var wantValid bool
			switch c.Type {
			case "module", "assert_unlinkable", "assert_uninstantiable", "assert_trap":
				if c.Filename == "" {
					continue
				}
				wantValid = true
			case "assert_invalid", "assert_malformed":
				if c.ModuleType == "text" {
					skippedText++
					continue
				}
			default:
				continue
			}
			if !strings.HasSuffix(c.Filename, ".wasm") {
				if strings.HasSuffix(c.Filename, ".wat") {
					skippedText++
				}
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, c.Filename))
			if err != nil {
				t.Fatal(err)
			}
			err = check(data)
			if wantValid {
				accepted++
				if err != nil {
					failures = append(failures, fmt.Sprintf("%s:%d %s %s: rejected: %v", name, c.Line, c.Type, c.Filename, err))
				}
			} else {
				rejected++
				var unsupported *UnsupportedError
				if err == nil {
					failures = append(failures, fmt.Sprintf("%s:%d %s %s: accepted, want %q", name, c.Line, c.Type, c.Filename, c.Text))
				} else if errors.As(err, &unsupported) {
					failures = append(failures, fmt.Sprintf("%s:%d %s %s: reported unsupported, want %q: %v", name, c.Line, c.Type, c.Filename, c.Text, err))
				}
			}
		}
	}
	sort.Strings(failures)
	t.Logf("scripts=%d valid=%d invalid=%d text-skipped=%d failures=%d", len(scripts), accepted, rejected, skippedText, len(failures))
	for i, f := range failures {
		if i == 60 {
			t.Errorf("... and %d more", len(failures)-i)
			break
		}
		t.Error(f)
	}
}
