// wapipe turns a WhatsApp account into a pipe: linked to it as a device (as WhatsApp Web is),
// `wapipe run` writes the text messages from allowed numbers to stdout as JSON Lines and sends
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
	"strings"
	"syscall"
)

// name is the program's name, in its messages, its default folder and on the phone's list of
// linked devices.
const name = "wapipe"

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
	cmd, rest := args[0], args[1:]
	noArgs := func() error {
		if len(rest) > 0 {
			return fmt.Errorf("%s takes no arguments", cmd)
		}
		return nil
	}
	switch cmd {
	case "link":
		if err := noArgs(); err != nil {
			return err
		}
		return cmdLink(ctx, *dir)
	case "unlink":
		if err := noArgs(); err != nil {
			return err
		}
		return cmdUnlink(ctx, *dir)
	case "run":
		if err := noArgs(); err != nil {
			return err
		}
		return cmdRun(ctx, *dir, stdin, stdout)
	case "allowed":
		if err := noArgs(); err != nil {
			return err
		}
		return cmdAllowed(*dir, stdout)
	case "allow", "disallow":
		return cmdAllow(*dir, cmd == "allow", rest, stdout)
	}
	return fmt.Errorf("no command %q\n\n%s", cmd, usage)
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
	}
	return nil
}

// cmdAllow adds or removes a number. The number may come in several words ("+47 123 45 678").
func cmdAllow(dir string, allow bool, args []string, stdout io.Writer) error {
	verb := "disallow"
	if allow {
		verb = "allow"
	}
	if len(args) == 0 {
		return fmt.Errorf("say which number: %s %s <number>", name, verb)
	}
	n, err := normalizeNumber(strings.Join(args, " "))
	if err != nil {
		return err
	}
	a, err := loadAllow(dir)
	if err != nil {
		return err
	}
	has := a.has(n)
	switch {
	case allow && has:
		fmt.Fprintf(stdout, "%s is already allowed.\n", n)
		return nil
	case !allow && !has:
		fmt.Fprintf(stdout, "%s wasn't allowed.\n", n)
		return nil
	case allow:
		a.Allow = append(a.Allow, n)
	default:
		var keep []string
		for _, x := range a.Allow {
			if x != n {
				keep = append(keep, x)
			}
		}
		a.Allow = keep
	}
	if err := saveAllow(dir, a); err != nil {
		return err
	}
	if allow {
		fmt.Fprintf(stdout, "Allowed %s.\n", n)
	} else {
		fmt.Fprintf(stdout, "Disallowed %s.\n", n)
	}
	return nil
}
