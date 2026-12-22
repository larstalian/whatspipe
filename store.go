package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	deviceFile = "device.db"
	allowFile  = "allowlist.json"
)

// defaultDir is $XDG_DATA_HOME/<name>, or ~/.local/share/<name> when XDG_DATA_HOME is unset or
// not absolute.
func defaultDir() (string, error) {
	if x := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(x) {
		return filepath.Join(x, name), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", name), nil
}

// prepareDir creates dir if needed and makes it and the files in it private to this user: the
// device store holds the linked account's keys, and whoever reads them can read and send its
// messages.
func prepareDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// MkdirAll leaves an existing folder's mode as it is.
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Type().IsRegular() {
			if err := os.Chmod(filepath.Join(dir, e.Name()), 0o600); err != nil {
				return err
			}
		}
	}
	return nil
}

// allowlist is allowlist.json: the numbers (E.164, "+4712345678") that may message the account
// and be messaged through it. Empty means nobody.
type allowlist struct {
	Allow []string `json:"allow"`
}

func loadAllow(dir string) (allowlist, error) {
	var a allowlist
	path := filepath.Join(dir, allowFile)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return a, fmt.Errorf("%s: %w", path, err)
	}
	// The file may have been edited by hand.
	for i, n := range a.Allow {
		if a.Allow[i], err = normalizeNumber(n); err != nil {
			return allowlist{}, fmt.Errorf("%s: %w", path, err)
		}
	}
	return a, nil
}

// saveAllow writes allowlist.json whole, through a rename, so a running pipe never reads half
// of it.
func saveAllow(dir string, a allowlist) error {
	if a.Allow == nil {
		a.Allow = []string{}
	}
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+allowFile+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, allowFile))
}

// allowedIn says whether a number is on dir's allowlist, reading it each time, so `allow` and
// `disallow` take effect in a running pipe at once. An allowlist that can't be read allows
// nobody.
func allowedIn(dir string) func(number string) bool {
	return func(n string) bool {
		a, err := loadAllow(dir)
		if err != nil {
			log.Printf("reading the allowlist: %v (treating it as empty)", err)
			return false
		}
		return a.has(n)
	}
}

func (a allowlist) has(number string) bool {
	return number != "" && slices.Contains(a.Allow, number)
}

// normalizeNumber turns "+47 123 45 678", "+47-123-45-678", "(+47) 12345678" or
// "0047 12345678" into "+4712345678". The country code is required: a number without "+" or
// "00" in front is refused rather than guessed at.
func normalizeNumber(s string) (string, error) {
	t := strings.TrimSpace(s)
	switch {
	case strings.HasPrefix(t, "+"):
		t = t[1:]
	case strings.HasPrefix(t, "(+"):
		t = t[2:]
		if i := strings.IndexByte(t, ')'); i >= 0 {
			t = t[:i] + t[i+1:]
		}
	case strings.HasPrefix(t, "00"):
		t = t[2:]
	default:
		return "", fmt.Errorf("%q: give the number in international form with its country code, like +4712345678", s)
	}
	var b strings.Builder
	for _, r := range t {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '.' || r == '(' || r == ')':
		default:
			return "", fmt.Errorf("%q isn't a phone number", s)
		}
	}
	n := b.String()
	// E.164: at most 15 digits, country codes don't start with 0.
	if len(n) < 7 || len(n) > 15 || n[0] == '0' {
		return "", fmt.Errorf("%q isn't a phone number with its country code, like +4712345678", s)
	}
	return "+" + n, nil
}
