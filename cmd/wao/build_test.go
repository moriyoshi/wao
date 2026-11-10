package main

import (
	"reflect"
	"testing"
)

func TestParseGoArgs(t *testing.T) {
	parsed, err := parseGoArgs([]string{"-o", "out", "-tags=a,b", "-v", "-count", "1", "./x", "-mod", "mod", "./y", "-args", "ignored"})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.tags != "a,b" || parsed.mod != "mod" || !reflect.DeepEqual(parsed.packages, []string{"./x", "./y"}) {
		t.Fatalf("parsed = %+v", parsed)
	}
	for _, reserved := range []string{"-modfile=x", "-overlay", "--overlay=y"} {
		if _, err := parseGoArgs([]string{reserved}); err == nil {
			t.Errorf("%s was accepted", reserved)
		}
	}
	if _, err := parseGoArgs([]string{"-o"}); err == nil {
		t.Error("missing value was accepted")
	}
}

func TestGoCPU(t *testing.T) {
	for setting, want := range map[string]string{
		"":                "cpu=armv8.0-a",
		"v8.0":            "cpu=armv8.0-a",
		"v8.0,lse":        "cpu=armv8.0-a+lse",
		"v8.1":            "cpu=armv8.0-a+lse",
		"v9.3,crypto":     "cpu=armv8.0-a+pmull+lse",
		"v8.0,lse,crypto": "cpu=armv8.0-a+pmull+lse",
	} {
		cpu, err := arm64CPU(setting)
		if err != nil {
			t.Errorf("GOARM64=%s: %v", setting, err)
			continue
		}
		if got := cpuStamp(cpu); got != want {
			t.Errorf("GOARM64=%s: %s, want %s", setting, got, want)
		}
		if _, err := cpu.Resolve("arm64"); err != nil {
			t.Errorf("GOARM64=%s: %v", setting, err)
		}
	}
	for _, setting := range []string{"v8", "v8.10", "v10.0", "v8.0,", "v8.0,sve", "8.0"} {
		if _, err := arm64CPU(setting); err == nil {
			t.Errorf("GOARM64=%s was accepted", setting)
		}
	}
	for _, level := range []string{"", "v1", "v2", "v3", "v4"} {
		cpu, err := amd64CPU(level)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cpu.Resolve("amd64"); err != nil {
			t.Errorf("GOAMD64=%s: %v", level, err)
		}
	}
	if _, err := amd64CPU("v5"); err == nil {
		t.Error("GOAMD64=v5 was accepted")
	}
}

func TestCheckGoVersion(t *testing.T) {
	for v, ok := range map[string]bool{
		"go1.25.9": false, "go1.26": false, "go1.26.10": false, "go1.26.11": true, "go1.26.12": true,
		"go1.27.0": false, "go1.27rc1": false, "go1.27.2": false, "go1.27.4": true, "go1.28.0": true, "go1.28rc1": true,
		"devel go1.28-0123abcd Mon Nov 9 2026": true,
	} {
		if err := checkGoVersion(v); (err == nil) != ok {
			t.Errorf("%s: err = %v", v, err)
		}
	}
}
