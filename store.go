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
	"time"
)

const (
	deviceFile = "device.db"
	allowFile  = "allowlist.json"
	lockName   = "allowlist.lock"
)

// ownFiles are the files whatspipe keeps in its folder; it touches no others.
var ownFiles = []string{
	deviceFile, deviceFile + "-wal", deviceFile + "-shm", deviceFile + "-journal",
	allowFile, "." + allowFile + ".tmp", lockName,
}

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

// prepareDir creates dir if needed and makes it and whatspipe's files in it private to this user:
// the device store holds the linked account's keys, and whoever reads them can read and send
// its messages. A folder that already holds other files and none of whatspipe's is refused, so
// a mistyped --dir can't change the modes of files that aren't whatspipe's.
func prepareDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(dir, 0o700)
	}
	if err != nil {
		return err
	}
	own := func(e os.DirEntry) bool { return slices.Contains(ownFiles, e.Name()) }
	if len(entries) > 0 && !slices.ContainsFunc(entries, own) {
		return fmt.Errorf("%s has other files in it and none of %s's: give --dir a new or empty folder", dir, name)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	for _, e := range entries {
		if own(e) && e.Type().IsRegular() {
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
	// Allowed numbers whose WhatsApp identity changed (since when): they count as not allowed
	// until `allow` is run for them again.
	Held map[string]time.Time `json:"held,omitempty"`
	// The WhatsApp account (its LID) each allowed number was first seen with. A message from
	// the number by another account holds it, as a changed key does.
	LIDs map[string]string `json:"lids,omitempty"`
}

func loadAllow(dir string) (allowlist, error) {
	a := allowlist{Held: map[string]time.Time{}, LIDs: map[string]string{}}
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
	held := map[string]time.Time{}
	for n, t := range a.Held {
		norm, err := normalizeNumber(n)
		if err != nil {
			return allowlist{}, fmt.Errorf("%s: %w", path, err)
		}
		held[norm] = t
	}
	a.Held = held
	lids := map[string]string{}
	for n, l := range a.LIDs {
		norm, err := normalizeNumber(n)
		if err != nil {
			return allowlist{}, fmt.Errorf("%s: %w", path, err)
		}
		lids[norm] = l
	}
	a.LIDs = lids
	return a, nil
}

// updateAllow changes allowlist.json under an exclusive lock, so whatspipe processes changing it
// at once (run holding a number while `allow` runs) don't lose each other's changes. change
// says whether it changed anything to save.
func updateAllow(dir string, change func(a *allowlist) bool) error {
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close() // and with it the lock
	if err := lockFile(f); err != nil {
		return fmt.Errorf("locking the allowlist: %w", err)
	}
	a, err := loadAllow(dir)
	if err != nil {
		return err
	}
	if !change(&a) {
		return nil
	}
	return saveAllow(dir, a)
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

// allowedIn says whether a number is on dir's allowlist and not held, reading it each time, so
// `allow` and `disallow` take effect in a running pipe at once. An allowlist that can't be read
// allows nobody.
func allowedIn(dir string) func(number string) bool {
	return func(n string) bool {
		a, err := loadAllow(dir)
		if err != nil {
			log.Printf("reading the allowlist: %v (treating it as empty)", err)
			return false
		}
		return a.ok(n)
	}
}

// holdIn holds an allowed number whose WhatsApp identity changed, and says whether that's new
// (false for a number not on the allowlist, or already held). An error means it may not be
// saved.
func holdIn(dir string, now func() time.Time) func(number string) (bool, error) {
	return func(n string) (bool, error) {
		held := false
		err := updateAllow(dir, func(a *allowlist) bool {
			if !a.has(n) || a.held(n) {
				return false
			}
			a.Held[n] = now().UTC()
			held = true
			return true
		})
		return held || err != nil, err
	}
}

// lidIn checks an allowed number's message came from the WhatsApp account (LID) it was first
// seen with, and records it the first time. False: another account wrote as that number.
func lidIn(dir string) func(number, lid string) (bool, error) {
	return func(n, lid string) (bool, error) {
		same := true
		err := updateAllow(dir, func(a *allowlist) bool {
			if !a.ok(n) || lid == "" {
				return false
			}
			switch was := a.LIDs[n]; was {
			case lid:
				return false
			case "":
				a.LIDs[n] = lid
				return true
			}
			same = false
			return false
		})
		if err != nil {
			return false, err
		}
		return same, nil
	}
}

// has: n is on the allowlist, held or not.
func (a allowlist) has(n string) bool {
	return n != "" && slices.Contains(a.Allow, n)
}

func (a allowlist) held(n string) bool {
	_, ok := a.Held[n]
	return ok
}

// ok: n is on the allowlist and not held.
func (a allowlist) ok(n string) bool {
	return a.has(n) && !a.held(n)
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
