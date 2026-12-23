package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClient records what the pipe asks of WhatsApp.
type fakeClient struct {
	mu      sync.Mutex
	sent    []In // To, Text
	reads   []In // ID, From
	sendErr error
	readErr error
	n       int
	kept    []string // ids Remember was told of
}

func (f *fakeClient) Remember(in Incoming) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kept = append(f.kept, in.ID)
}

func (f *fakeClient) Send(_ context.Context, to, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return "", f.sendErr
	}
	f.sent = append(f.sent, In{To: to, Text: text})
	f.n++
	return fmt.Sprintf("WAID%d", f.n), nil
}

func (f *fakeClient) MarkRead(_ context.Context, id, from string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, In{ID: id, From: from})
	return f.readErr
}

// syncBuffer is stdout, written from more than one goroutine.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newTestPipe(allow ...string) (*Pipe, *fakeClient, *syncBuffer) {
	out := &syncBuffer{}
	fc := &fakeClient{}
	p := NewPipe(out, fc, func(n string) bool {
		for _, a := range allow {
			if a == n {
				return true
			}
		}
		return false
	})
	return p, fc, out
}

// lines is stdout split into its lines, each checked to be one JSON object.
func lines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var got []map[string]any
	if out == "" {
		return nil
	}
	if !strings.HasSuffix(out, "\n") {
		t.Fatalf("stdout doesn't end in a newline: %q", out)
	}
	for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("stdout line isn't a JSON object: %q: %v", l, err)
		}
		got = append(got, m)
	}
	return got
}

func TestEncodeEvents(t *testing.T) {
	p, _, out := newTestPipe("+4712345678")
	p.Connected("+4711111111")
	p.Disconnected()
	p.Connected("+4711111111")
	p.Message(Incoming{
		ID:   "3EB0ABC",
		From: "+4712345678",
		Text: `hi <there> & "you"`,
		Time: time.Date(2026, 12, 22, 14, 30, 0, 0, time.FixedZone("CET", 3600)),
	})
	p.Message(Incoming{ID: "3EB0DEF", From: "+4712345678", Text: "look", Media: "image", Time: time.Unix(0, 0)})
	p.Unlinked()
	want := `{"type":"ready","me":"+4711111111"}
{"type":"disconnected"}
{"type":"connected"}
{"type":"message","id":"3EB0ABC","from":"+4712345678","text":"hi <there> & \"you\"","time":"2026-12-22T13:30:00Z"}
{"type":"message","id":"3EB0DEF","from":"+4712345678","text":"look","time":"1970-01-01T00:00:00Z","media":"image"}
{"type":"unlinked"}
`
	if out.String() != want {
		t.Fatalf("stdout:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestMessageFiltering(t *testing.T) {
	p, _, out := newTestPipe("+4712345678")
	now := time.Now()
	cases := []struct {
		in   Incoming
		pass bool
	}{
		{Incoming{ID: "a", From: "+4712345678", Text: "yes", Time: now}, true},
		{Incoming{ID: "b", From: "+4787654321", Text: "stranger", Time: now}, false},
		{Incoming{ID: "c", From: "", Text: "unknown number", Time: now}, false},
		{Incoming{ID: "d", From: "+4712345678", Text: "", Time: now}, false},
		{Incoming{ID: "", From: "+4712345678", Text: "no id", Time: now}, false},
	}
	for _, c := range cases {
		if got := p.Message(c.in); got != c.pass {
			t.Errorf("Message(%+v) = %v, want %v", c.in, got, c.pass)
		}
	}
	got := lines(t, out.String())
	if len(got) != 1 || got[0]["id"] != "a" {
		t.Fatalf("stdout: %q", out.String())
	}
}

func serve(t *testing.T, p *Pipe, stdin string) {
	t.Helper()
	if err := p.Serve(context.Background(), strings.NewReader(stdin)); err != nil {
		t.Fatalf("Serve: %v", err)
	}
}

func TestSend(t *testing.T) {
	p, fc, out := newTestPipe("+4712345678")
	serve(t, p, `{"type":"send","to":"+47 123 45 678","text":"hello\nthere","ref":"r1"}`+"\n")
	if len(fc.sent) != 1 || fc.sent[0].To != "+4712345678" || fc.sent[0].Text != "hello\nthere" {
		t.Fatalf("sent: %+v", fc.sent)
	}
	if out.String() != `{"type":"sent","ref":"r1","id":"WAID1"}`+"\n" {
		t.Fatalf("stdout: %q", out.String())
	}
}

func TestSendRefusedToStrangers(t *testing.T) {
	p, fc, out := newTestPipe("+4712345678")
	serve(t, p, strings.Join([]string{
		`{"type":"send","to":"+4787654321","text":"hi","ref":"stranger"}`,
		`{"type":"send","to":"4712345678","text":"hi","ref":"no-plus"}`,
		`{"type":"send","to":"","text":"hi","ref":"empty"}`,
		`{"type":"send","to":"4712345678@s.whatsapp.net","text":"hi","ref":"jid"}`,
		`{"type":"send","to":"120363000000000000@g.us","text":"hi","ref":"group"}`,
	}, "\n"))
	if len(fc.sent) != 0 {
		t.Fatalf("sent to someone not allowed: %+v", fc.sent)
	}
	got := lines(t, out.String())
	if len(got) != 5 {
		t.Fatalf("stdout: %q", out.String())
	}
	for i, ref := range []string{"stranger", "no-plus", "empty", "jid", "group"} {
		if got[i]["type"] != "error" || got[i]["ref"] != ref || got[i]["message"] == "" {
			t.Errorf("line %d: %v", i, got[i])
		}
	}
	if !strings.Contains(got[0]["message"].(string), "allowlist") {
		t.Errorf("refusal doesn't say why: %v", got[0])
	}
}

func TestSendErrors(t *testing.T) {
	p, fc, out := newTestPipe("+4712345678")
	serve(t, p, `{"type":"send","to":"+4712345678","text":"  ","ref":"blank"}`+"\n")
	fc.sendErr = errors.New("websocket not connected")
	serve(t, p, `{"type":"send","to":"+4712345678","text":"hi","ref":"down"}`+"\n")
	want := `{"type":"error","ref":"blank","message":"no text"}
{"type":"error","ref":"down","message":"websocket not connected"}
`
	if out.String() != want {
		t.Fatalf("stdout:\n%s", out.String())
	}
}

func TestBadInputKeepsGoing(t *testing.T) {
	p, fc, out := newTestPipe("+4712345678")
	serve(t, p, strings.Join([]string{
		`not json`,
		``,
		`   `,
		`{"type":"send","to":"+4712345678","text":"after junk","ref":"ok"}`,
		`["an","array"]`,
		`{"type":"dance","ref":"x"}`,
		`{"type":"send","to":"+4712345678","text":"last line, no newline","ref":"last"}`,
	}, "\n"))
	got := lines(t, out.String())
	types := []string{}
	for _, g := range got {
		types = append(types, g["type"].(string)+":"+str(g["ref"]))
	}
	want := "error: sent:ok error: error:x sent:last"
	if strings.Join(types, " ") != want {
		t.Fatalf("got %v, want %s\n%s", types, want, out.String())
	}
	if len(fc.sent) != 2 {
		t.Fatalf("sent: %+v", fc.sent)
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func TestRead(t *testing.T) {
	p, fc, out := newTestPipe("+4712345678")
	serve(t, p, `{"type":"read","id":"3EB0ABC","from":"+4712345678"}`+"\n")
	if len(fc.reads) != 1 || fc.reads[0].ID != "3EB0ABC" || fc.reads[0].From != "+4712345678" {
		t.Fatalf("reads: %+v", fc.reads)
	}
	if out.String() != "" {
		t.Fatalf("a read wrote to stdout: %q", out.String())
	}
	// Best effort: WhatsApp refusing it is only logged.
	fc.readErr = errors.New("nope")
	serve(t, p, `{"type":"read","id":"3EB0ABC","from":"+4712345678"}`+"\n")
	if out.String() != "" {
		t.Fatalf("a failed read wrote to stdout: %q", out.String())
	}
	// A malformed request is answered.
	serve(t, p, `{"type":"read","from":"+4712345678","ref":"r"}`+"\n"+`{"type":"read","id":"X","from":"junk"}`+"\n")
	got := lines(t, out.String())
	if len(got) != 2 || got[0]["type"] != "error" || got[0]["ref"] != "r" || got[1]["type"] != "error" {
		t.Fatalf("stdout: %q", out.String())
	}
	if len(fc.reads) != 2 {
		t.Fatalf("malformed reads reached WhatsApp: %+v", fc.reads)
	}
}

func TestDecodeIgnoresUnknownFields(t *testing.T) {
	p, fc, out := newTestPipe("+4712345678")
	serve(t, p, `{"type":"send","to":"+4712345678","text":"hi","ref":"r","future":{"x":1}}`+"\n")
	if len(fc.sent) != 1 || !strings.Contains(out.String(), `"type":"sent"`) {
		t.Fatalf("stdout: %q", out.String())
	}
}

func TestLongLine(t *testing.T) {
	p, fc, out := newTestPipe("+4712345678")
	long := `{"type":"send","to":"+4712345678","text":"` + strings.Repeat("x", maxLine) + `","ref":"big"}`
	serve(t, p, long+"\n"+`{"type":"send","to":"+4712345678","text":"small","ref":"small"}`+"\n")
	got := lines(t, out.String())
	if len(got) != 2 || got[0]["type"] != "error" || got[1]["type"] != "sent" || got[1]["ref"] != "small" {
		t.Fatalf("stdout: %q", out.String())
	}
	if len(fc.sent) != 1 || fc.sent[0].Text != "small" {
		t.Fatalf("sent: %d", len(fc.sent))
	}
}

// Stdin ending ends Serve with nil, after every line before it is handled.
func TestEOF(t *testing.T) {
	p, fc, out := newTestPipe("+4712345678")
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- p.Serve(context.Background(), r) }()
	if _, err := io.WriteString(w, `{"type":"send","to":"+4712345678","text":"one","ref":"1"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("Serve ended before stdin did: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := io.WriteString(w, `{"type":"send","to":"+4712345678","text":"two","ref":"2"}`); err != nil {
		t.Fatal(err)
	}
	w.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve at EOF: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve didn't end at EOF")
	}
	if len(fc.sent) != 2 || len(lines(t, out.String())) != 2 {
		t.Fatalf("sent %d, stdout %q", len(fc.sent), out.String())
	}
}

func TestReadErrorEndsServe(t *testing.T) {
	p, _, _ := newTestPipe()
	r, w := io.Pipe()
	w.CloseWithError(errors.New("broken"))
	if err := p.Serve(context.Background(), r); err == nil {
		t.Fatal("a stdin that can't be read ended Serve without an error")
	}
}

// Events from WhatsApp and answers to stdin write stdout at once; each line stays whole.
func TestConcurrentWrites(t *testing.T) {
	p, _, out := newTestPipe("+4712345678")
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 200 {
			p.Message(Incoming{ID: "m", From: "+4712345678", Text: strings.Repeat("y", 500), Time: time.Now()})
		}
	})
	wg.Go(func() {
		var b strings.Builder
		for range 200 {
			b.WriteString(`{"type":"send","to":"+4712345678","text":"hi","ref":"r"}` + "\n")
		}
		_ = p.Serve(context.Background(), strings.NewReader(b.String()))
	})
	wg.Wait()
	if got := lines(t, out.String()); len(got) != 400 {
		t.Fatalf("%d lines", len(got))
	}
}

func TestReadRefusedToStrangers(t *testing.T) {
	p, fc, out := newTestPipe("+4712345678")
	serve(t, p, `{"type":"read","id":"3EB0ABC","from":"+4787654321","ref":"r"}`+"\n")
	if len(fc.reads) != 0 {
		t.Fatalf("a receipt went to a stranger: %+v", fc.reads)
	}
	got := lines(t, out.String())
	if len(got) != 1 || got[0]["type"] != "error" || got[0]["ref"] != "r" ||
		!strings.Contains(str(got[0]["message"]), "allowlist") {
		t.Fatalf("stdout: %q", out.String())
	}
}

// Only messages passed on are remembered for read receipts.
func TestRememberOnlyPassed(t *testing.T) {
	p, fc, _ := newTestPipe("+4712345678")
	p.Message(Incoming{ID: "stranger", From: "+4787654321", Text: "hi", Time: time.Now()})
	p.Message(Incoming{ID: "nonumber", From: "", Text: "hi", Time: time.Now()})
	p.Message(Incoming{ID: "friend", From: "+4712345678", Text: "hi", Time: time.Now()})
	if strings.Join(fc.kept, ",") != "friend" {
		t.Fatalf("remembered %v", fc.kept)
	}
}
