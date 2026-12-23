package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeNumber(t *testing.T) {
	good := map[string]string{
		"+4712345678":       "+4712345678",
		"+47 123 45 678":    "+4712345678",
		"+47-123-45-678":    "+4712345678",
		" +47.123.45.678 ":  "+4712345678",
		"(+47) 123 45 678":  "+4712345678",
		"0047 12345678":     "+4712345678",
		"+1 (555) 010-0000": "+15550100000",
	}
	for in, want := range good {
		got, err := normalizeNumber(in)
		if err != nil || got != want {
			t.Errorf("normalizeNumber(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	bad := []string{
		"", "+", "4712345678", "12345678", "+47 abc", "+47123x", "+12345",
		"+1234567890123456", "+0471234567", "++4712345678", "+47/12345678",
		"4712345678@s.whatsapp.net", "+47\n12345678",
	}
	for _, in := range bad {
		if got, err := normalizeNumber(in); err == nil {
			t.Errorf("normalizeNumber(%q) = %q, want an error", in, got)
		}
	}
}

func TestAllowlistEmptyIsNobody(t *testing.T) {
	dir := t.TempDir()
	allowed := allowedIn(dir)
	if allowed("+4712345678") {
		t.Fatal("no allowlist file allowed a number")
	}
	if err := saveAllow(dir, allowlist{}); err != nil {
		t.Fatal(err)
	}
	if allowed("+4712345678") || allowed("") {
		t.Fatal("an empty allowlist allowed a number")
	}
}

func TestAllowlistReread(t *testing.T) {
	dir := t.TempDir()
	allowed := allowedIn(dir)
	if err := saveAllow(dir, allowlist{Allow: []string{"+4712345678"}}); err != nil {
		t.Fatal(err)
	}
	if !allowed("+4712345678") || allowed("+4787654321") {
		t.Fatal("allowlist not read")
	}
	if err := saveAllow(dir, allowlist{Allow: []string{"+4787654321"}}); err != nil {
		t.Fatal(err)
	}
	if allowed("+4712345678") || !allowed("+4787654321") {
		t.Fatal("a changed allowlist wasn't read again")
	}
}

func TestAllowlistHandEdited(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, allowFile), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	allowed := allowedIn(dir)
	write(`{"allow":["+47 123 45 678"]}`)
	if !allowed("+4712345678") {
		t.Fatal("a hand-written number with spaces wasn't normalised")
	}
	// Broken or junk: nobody, rather than a guess.
	write(`{"allow":["+4712345678", "junk"]}`)
	if allowed("+4712345678") {
		t.Fatal("an allowlist with junk in it allowed a number")
	}
	write(`{"allow":`)
	if allowed("+4712345678") {
		t.Fatal("unreadable allowlist allowed a number")
	}
}

func TestPrepareDirModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	chmod(t, dir, 0o755)
	f := filepath.Join(dir, deviceFile)
	if err := os.WriteFile(f, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	chmod(t, f, 0o644)
	if err := prepareDir(dir); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{dir: 0o700, f: 0o600} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s: mode %o, want %o", path, st.Mode().Perm(), want)
		}
	}
}

func TestDefaultDir(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/data")
	if d, _ := defaultDir(); d != filepath.Join("/data", name) {
		t.Errorf("with XDG_DATA_HOME: %s", d)
	}
	t.Setenv("XDG_DATA_HOME", "relative")
	t.Setenv("HOME", "/home/someone")
	if d, _ := defaultDir(); d != filepath.Join("/home/someone", ".local", "share", name) {
		t.Errorf("without an absolute XDG_DATA_HOME: %s", d)
	}
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

// Only whatspipe's own files are made private; anything else in its folder is left as it is.
func TestPrepareDirLeavesOtherFiles(t *testing.T) {
	dir := t.TempDir()
	own := filepath.Join(dir, allowFile)
	other := filepath.Join(dir, "build.sh")
	if err := os.WriteFile(own, []byte(`{"allow":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	chmod(t, own, 0o644)
	if err := os.WriteFile(other, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	chmod(t, other, 0o755)
	if err := prepareDir(dir); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, own); m != 0o600 {
		t.Errorf("allowlist: %o", m)
	}
	if m := mode(t, other); m != 0o755 {
		t.Errorf("someone else's file changed to %o", m)
	}
}

// A folder of other files, none of them whatspipe's, is refused and left as it is.
func TestPrepareDirRefusesOthersFolder(t *testing.T) {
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
	if err := prepareDir(dir); err == nil {
		t.Fatal("a folder of other files was taken")
	}
	if m := mode(t, script); m != 0o755 {
		t.Errorf("build.sh: %o", m)
	}
	if m := mode(t, dir); m != 0o755 {
		t.Errorf("folder: %o", m)
	}
	// An empty folder is fine, and made private.
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	chmod(t, empty, 0o755)
	if err := prepareDir(empty); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, empty); m != 0o700 {
		t.Errorf("empty folder: %o", m)
	}
}

// chmod sets a mode whatever the umask (TestRunNotLinked sets whatspipe's own).
func chmod(t *testing.T, path string, m os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, m); err != nil {
		t.Fatal(err)
	}
}
