package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cli(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	var out syncBuffer
	err := run(context.Background(), append([]string{"--dir", dir}, args...), strings.NewReader(""), &out)
	return out.String(), err
}

func TestAllowCommands(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	if out, err := cli(t, dir, "allowed"); err != nil || out != "" {
		t.Fatalf("allowed on a new store: %q %v", out, err)
	}
	if _, err := cli(t, dir, "allow", "+47", "123", "45", "678"); err != nil {
		t.Fatal(err)
	}
	if _, err := cli(t, dir, "allow", "0044 20 7946 0000"); err != nil {
		t.Fatal(err)
	}
	if out, _ := cli(t, dir, "allow", "+4712345678"); !strings.Contains(out, "already") {
		t.Fatalf("allowing twice: %q", out)
	}
	if out, _ := cli(t, dir, "allowed"); out != "+4712345678\n+442079460000\n" {
		t.Fatalf("allowed: %q", out)
	}
	if _, err := cli(t, dir, "disallow", "+47-123-45-678"); err != nil {
		t.Fatal(err)
	}
	if out, _ := cli(t, dir, "allowed"); out != "+442079460000\n" {
		t.Fatalf("after disallow: %q", out)
	}
	for _, junk := range [][]string{{"allow"}, {"allow", "12345678"}, {"allow", "+47abc"}, {"disallow"}} {
		if _, err := cli(t, dir, junk...); err == nil {
			t.Errorf("%v: no error", junk)
		}
	}
	st, err := os.Stat(dir)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("store dir: %v %v", st.Mode(), err)
	}
	st, err = os.Stat(filepath.Join(dir, allowFile))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("allowlist: %v %v", st.Mode(), err)
	}
}

func TestUsage(t *testing.T) {
	dir := t.TempDir()
	if out, err := cli(t, dir, "help"); err != nil || !strings.Contains(out, "usage:") {
		t.Fatalf("help: %q %v", out, err)
	}
	if err := run(context.Background(), []string{"-h"}, nil, &syncBuffer{}); err != nil {
		t.Fatalf("-h: %v", err)
	}
	for _, args := range [][]string{{}, {"frobnicate"}, {"run", "extra"}, {"allowed", "x"}} {
		if _, err := cli(t, dir, args...); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
	if err := run(context.Background(), []string{"--nope", "run"}, nil, &syncBuffer{}); err == nil {
		t.Error("unknown flag: no error")
	}
}

// A command or its arguments being wrong touches nothing on disk.
func TestNothingTouchedBeforeCommandChecked(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	chmod(t, dir, 0o755)
	script := filepath.Join(dir, "build.sh")
	if err := os.WriteFile(script, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	chmod(t, script, 0o755)
	bad := [][]string{{"frobnicate"}, {"allow", "junk"}, {"allow"}, {"run", "extra"}, {"link", "x"}}
	for _, args := range bad {
		if _, err := cli(t, dir, args...); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
	// And a good command refuses a folder that isn't whatspipe's.
	if _, err := cli(t, dir, "allowed"); err == nil {
		t.Error("allowed in someone else's folder: no error")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || mode(t, script) != 0o755 || mode(t, dir) != 0o755 {
		t.Fatalf("folder changed: %d entries, build.sh %o, folder %o", len(entries), mode(t, script), mode(t, dir))
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if _, err := cli(t, missing, "frobnicate"); err == nil {
		t.Error("no error")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("a bad command created the folder: %v", err)
	}
}
