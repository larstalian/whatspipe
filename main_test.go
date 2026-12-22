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
