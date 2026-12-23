// whatspipe turns a WhatsApp account into a pipe: linked to it as a device (as WhatsApp Web is),
// `whatspipe run` writes the text messages from allowed numbers to stdout as JSON Lines and sends
// the messages written to its stdin. See README.md for the protocol.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

// name is the program's name, in its messages, its default folder and on the phone's list of
// linked devices.
const name = "whatspipe"

const usage = name + ` turns a WhatsApp account into a stdin/stdout pipe.

usage: ` + name + ` [--dir DIR] <command>

  link               link to a WhatsApp account (scan the QR code with its phone)
  allow <number>     let <number> (like +4712345678) message the account and be messaged
  disallow <number>  take <number> off the allowlist
  allowed            print the allowlist, one number per line
  run                the pipe: messages out on stdout, requests in on stdin (JSON Lines)
  unlink             log this device out and delete its keys

  --dir DIR          where the keys and the allowlist are kept
                     (default $XDG_DATA_HOME/` + name + ` or ~/.local/share/` + name + `)

Exit codes of run: 0 stdin ended or stopped by a signal, 1 error, 2 not linked,
3 WhatsApp unlinked the device.`

func main() {
	setUmask()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, name+":", err)
		var e exitError
		if errors.As(err, &e) {
			os.Exit(e.code)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, usage)
			return nil
		}
		return fmt.Errorf("%v\n\n%s", err, usage)
	}
	args = fs.Args()
	if len(args) == 0 {
		return errors.New(usage)
	}
	if args[0] == "help" {
		fmt.Fprintln(stdout, usage)
		return nil
	}
	cmd, rest := args[0], args[1:]
	// The command and its arguments are checked before anything on disk is touched.
	var do func(dir string) error
	switch cmd {
	case "link":
		do = func(dir string) error { return cmdLink(ctx, dir) }
	case "unlink":
		do = func(dir string) error { return cmdUnlink(ctx, dir) }
	case "run":
		do = func(dir string) error { return cmdRun(ctx, dir, stdin, stdout) }
	case "allowed":
		do = func(dir string) error { return cmdAllowed(dir, stdout) }
	case "allow", "disallow":
		if len(rest) == 0 {
			return fmt.Errorf("say which number: %s %s <number>", name, cmd)
		}
		n, err := normalizeNumber(strings.Join(rest, " "))
		if err != nil {
			return err
		}
		rest = nil
		do = func(dir string) error { return cmdAllow(dir, cmd == "allow", n, stdout) }
	default:
		return fmt.Errorf("no command %q\n\n%s", cmd, usage)
	}
	if len(rest) > 0 {
		return fmt.Errorf("%s takes no arguments", cmd)
	}
	if *dir == "" {
		d, err := defaultDir()
		if err != nil {
			return err
		}
		*dir = d
	}
	if err := prepareDir(*dir); err != nil {
		return err
	}
	return do(*dir)
}

func cmdAllowed(dir string, stdout io.Writer) error {
	a, err := loadAllow(dir)
	if err != nil {
		return err
	}
	if len(a.Allow) == 0 {
		fmt.Fprintf(os.Stderr, "The allowlist is empty: nobody's messages are passed on. Add a number: %s allow <number>\n", name)
	}
	for _, n := range a.Allow {
		fmt.Fprintln(stdout, n)
		if t, ok := a.Held[n]; ok {
			fmt.Fprintf(os.Stderr, "%s is held: its WhatsApp identity changed at %s. Once you know it's still them, run %s allow %s\n",
				n, t.Format(time.RFC3339), name, n)
		}
	}
	return nil
}

// cmdAllow adds or removes number. Allowing a held number trusts its new identity; allowing a
// number again forgets the WhatsApp account it was seen with, so the next one is recorded.
func cmdAllow(dir string, allow bool, n string, stdout io.Writer) error {
	var said string
	err := updateAllow(dir, func(a *allowlist) bool {
		_, hadLID := a.LIDs[n]
		held, has := a.held(n), a.has(n)
		delete(a.LIDs, n)
		delete(a.Held, n)
		switch {
		case allow && held:
			said = fmt.Sprintf("Allowed %s again, with its new identity.", n)
		case allow && has:
			said = fmt.Sprintf("%s is already allowed.", n)
			return hadLID
		case allow:
			a.Allow = append(a.Allow, n)
			said = fmt.Sprintf("Allowed %s.", n)
		case !has:
			said = fmt.Sprintf("%s wasn't allowed.", n)
			return held || hadLID
		default:
			a.Allow = slices.DeleteFunc(a.Allow, func(x string) bool { return x == n })
			said = fmt.Sprintf("Disallowed %s.", n)
		}
		return true
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, said)
	return nil
}
