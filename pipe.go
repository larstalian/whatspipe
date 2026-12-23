package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"time"
)

// Out is a line whatspipe writes on stdout. Only the fields a type uses are set.
type Out struct {
	Type    string `json:"type"`
	Ref     string `json:"ref,omitempty"`
	Me      string `json:"me,omitempty"`
	ID      string `json:"id,omitempty"`
	From    string `json:"from,omitempty"`
	Text    string `json:"text,omitempty"`
	Time    string `json:"time,omitempty"`
	Media   string `json:"media,omitempty"`
	Message string `json:"message,omitempty"`
}

// In is a line read from stdin.
type In struct {
	Type string `json:"type"`
	To   string `json:"to"`
	Text string `json:"text"`
	Ref  string `json:"ref"`
	ID   string `json:"id"`
	From string `json:"from"`
}

// Incoming is a text message from a person in a one-to-one chat, as the WhatsApp side hands it
// over. Everything else was already dropped there.
type Incoming struct {
	ID   string
	From string // E.164; empty when the sender's number isn't known
	Text string
	// "image", "video" or "document" when Text is that media's caption.
	Media string
	Time  time.Time
	// Where a read receipt for it goes, as the Client knows it.
	Source any
	// The sender's WhatsApp account (its LID's user), when known.
	LID string
}

// Client is what the pipe needs from WhatsApp. Numbers are E.164.
type Client interface {
	Send(ctx context.Context, to, text string) (id string, err error)
	MarkRead(ctx context.Context, id, from string) error
	// Remember is told of each message passed on, before it's written out, so a read for it
	// can go where it came from.
	Remember(in Incoming)
}

// Pipe turns WhatsApp events into stdout lines and stdin lines into WhatsApp calls. Who it
// passes on, sends to and sends read receipts to is decided by Allowed, asked each time, so the
// allowlist can change while it runs.
type Pipe struct {
	Client  Client
	Allowed func(number string) bool
	// Hold stops allowing a number whose WhatsApp identity changed, and says whether it was
	// allowed until now. Nil: identity changes aren't acted on.
	Hold func(number string) (bool, error)
	// SameAccount says whether a message from number by account lid is from the account the
	// number was first seen with (recording it the first time). Nil: not checked.
	SameAccount func(number, lid string) (bool, error)
	// Fail ends the pipe: a hold couldn't be saved.
	Fail func(error)
	// How long one send may take.
	SendTimeout time.Duration

	mu    sync.Mutex
	out   *json.Encoder
	ready bool
	// Numbers held in this process only, because saving the hold failed.
	stuck map[string]bool
}

// Allows: number is allowed and not held.
func (p *Pipe) Allows(number string) bool {
	p.mu.Lock()
	stuck := p.stuck[number]
	p.mu.Unlock()
	return !stuck && p.Allowed(number)
}

// stick holds number in this process, as a hold that couldn't be saved, and ends the pipe:
// carrying on, the next look at the allowlist would let it through again.
func (p *Pipe) stick(number string, err error) {
	p.mu.Lock()
	if p.stuck == nil {
		p.stuck = map[string]bool{}
	}
	p.stuck[number] = true
	p.mu.Unlock()
	err = fmt.Errorf("%w; stopping, so %s's messages aren't passed on. Until you've checked it's still them: %s disallow %s", err, number, name, number)
	log.Print(err)
	if p.Fail != nil {
		p.Fail(err)
	}
}

func NewPipe(stdout io.Writer, c Client, allowed func(string) bool) *Pipe {
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	return &Pipe{Client: c, Allowed: allowed, SendTimeout: 30 * time.Second, out: enc}
}

// emit writes one line. Encode makes one Write per line, and stdout isn't buffered here, so
// each line goes out whole as soon as it's written.
func (p *Pipe) emit(o Out) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.out.Encode(o); err != nil {
		log.Printf("writing to stdout: %v", err)
	}
}

// Connected is called each time the connection is up and logged in: the first time it says
// "ready", after that "connected".
func (p *Pipe) Connected(me string) {
	p.mu.Lock()
	first := !p.ready
	p.ready = true
	p.mu.Unlock()
	if first {
		p.emit(Out{Type: "ready", Me: me})
	} else {
		p.emit(Out{Type: "connected"})
	}
}

func (p *Pipe) Disconnected() { p.emit(Out{Type: "disconnected"}) }

func (p *Pipe) Unlinked() { p.emit(Out{Type: "unlinked"}) }

// IdentityChanged is called when number's WhatsApp identity key changed: a reinstall, a new
// phone, or someone else holding the number now. An allowed number is held, and the consumer
// told once.
func (p *Pipe) IdentityChanged(number string) {
	if number == "" || p.Hold == nil {
		return
	}
	newly, err := p.Hold(number)
	if err != nil {
		p.stick(number, fmt.Errorf("couldn't save that %s is held: %w", number, err))
	}
	if !newly {
		return
	}
	log.Printf("%s's WhatsApp identity changed: its messages are dropped and nothing is sent to it until you run %s allow %s", number, name, number)
	p.emit(Out{Type: "identity_changed", From: number})
}

// Message passes in on when its sender is on the allowlist, and says whether it did.
func (p *Pipe) Message(in Incoming) bool {
	if in.ID == "" || in.From == "" || in.Text == "" || !p.Allows(in.From) {
		return false
	}
	if p.SameAccount != nil && in.LID != "" {
		same, err := p.SameAccount(in.From, in.LID)
		if err != nil {
			p.stick(in.From, fmt.Errorf("couldn't check or record %s's WhatsApp account: %w", in.From, err))
			return false
		}
		if !same {
			// Another account writes as this number now.
			p.IdentityChanged(in.From)
			return false
		}
	}
	p.Client.Remember(in)
	p.emit(Out{
		Type:  "message",
		ID:    in.ID,
		From:  in.From,
		Text:  in.Text,
		Media: in.Media,
		Time:  in.Time.UTC().Format(time.RFC3339),
	})
	return true
}

// maxLine is the longest stdin line read; WhatsApp's own limit on a text is far below it.
const maxLine = 1 << 20

// Serve handles stdin lines, one at a time and in order, until stdin ends (nil) or can't be
// read.
func (p *Pipe) Serve(ctx context.Context, stdin io.Reader) error {
	r := bufio.NewReaderSize(stdin, 64*1024)
	for {
		line, long, err := readLine(r)
		if long {
			p.emit(Out{Type: "error", Message: fmt.Sprintf("line longer than %d bytes", maxLine)})
		} else if strings.TrimSpace(line) != "" {
			p.Handle(ctx, line)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// readLine reads up to the next newline. A line past maxLine is read to its end and dropped
// (long).
func readLine(r *bufio.Reader) (line string, long bool, err error) {
	var b []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if !long {
			b = append(b, chunk...)
			if len(b) > maxLine {
				long, b = true, nil
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return string(b), long, err
	}
}

// Handle acts on one stdin line.
func (p *Pipe) Handle(ctx context.Context, line string) {
	var in In
	if err := json.Unmarshal([]byte(line), &in); err != nil {
		p.emit(Out{Type: "error", Message: "bad JSON: " + err.Error()})
		return
	}
	switch in.Type {
	case "send":
		p.send(ctx, in)
	case "read":
		p.read(ctx, in)
	default:
		p.emit(Out{Type: "error", Ref: in.Ref, Message: fmt.Sprintf("unknown type %q", in.Type)})
	}
}

func (p *Pipe) send(ctx context.Context, in In) {
	fail := func(msg string) { p.emit(Out{Type: "error", Ref: in.Ref, Message: msg}) }
	to, err := normalizeNumber(in.To)
	if err != nil {
		fail(err.Error())
		return
	}
	if !p.Allows(to) {
		fail(to + " isn't on the allowlist")
		return
	}
	if strings.TrimSpace(in.Text) == "" {
		fail("no text")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, p.SendTimeout)
	defer cancel()
	id, err := p.Client.Send(ctx, to, in.Text)
	if err != nil {
		fail(err.Error())
		return
	}
	p.emit(Out{Type: "sent", Ref: in.Ref, ID: id})
}

// read marks a message read. It's best effort: a failure from WhatsApp is only logged.
func (p *Pipe) read(ctx context.Context, in In) {
	if in.ID == "" {
		p.emit(Out{Type: "error", Ref: in.Ref, Message: "read needs the message's id"})
		return
	}
	from, err := normalizeNumber(in.From)
	if err != nil {
		p.emit(Out{Type: "error", Ref: in.Ref, Message: err.Error()})
		return
	}
	if !p.Allows(from) {
		p.emit(Out{Type: "error", Ref: in.Ref, Message: from + " isn't on the allowlist"})
		return
	}
	ctx, cancel := context.WithTimeout(ctx, p.SendTimeout)
	defer cancel()
	if err := p.Client.MarkRead(ctx, in.ID, from); err != nil {
		log.Printf("marking %s read: %v", in.ID, err)
	}
}
