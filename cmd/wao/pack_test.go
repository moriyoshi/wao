package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wao/link"
)

const objectFixture = "../../e2e/testdata/emscripten/objects/dup_b.o"

func writeFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadInputsPassesLinkedModuleThrough(t *testing.T) {
	module := []byte("\x00asm\x01\x00\x00\x00")
	data, err := readInputs([]string{writeFile(t, "m.wasm", module)}, link.Options{})
	if err != nil || !bytes.Equal(data, module) {
		t.Errorf("%x, %v", data, err)
	}
}

func TestReadInputsRejectsMixedInputs(t *testing.T) {
	linked := writeFile(t, "m.wasm", []byte("\x00asm\x01\x00\x00\x00"))
	_, err := readInputs([]string{objectFixture, linked}, link.Options{})
	if err == nil || !strings.Contains(err.Error(), "packed on its own") {
		t.Errorf("err = %v", err)
	}
	_, err = readInputs([]string{linked, linked}, link.Options{})
	if err == nil || !strings.Contains(err.Error(), "packed on its own") {
		t.Errorf("two linked modules: err = %v", err)
	}
}

func TestReadInputsLinksObjects(t *testing.T) {
	data, err := readInputs([]string{objectFixture}, link.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if link.IsObject(data) {
		t.Error("the result is still a relocatable object")
	}
}
