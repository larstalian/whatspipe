package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// fakeIdentities is an identity store as whatsmeow's SQL one behaves.
type fakeIdentities struct {
	mu   sync.Mutex
	keys map[string][32]byte
}

func (f *fakeIdentities) PutIdentity(_ context.Context, address string, key [32]byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys[address] = key
	return nil
}

func (f *fakeIdentities) DeleteAllIdentities(_ context.Context, phone string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for a := range f.keys {
		if strings.HasPrefix(a, phone+":") {
			delete(f.keys, a)
		}
	}
	return nil
}

func (f *fakeIdentities) DeleteIdentity(_ context.Context, address string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.keys, address)
	return nil
}

func (f *fakeIdentities) IsTrustedIdentity(_ context.Context, address string, key [32]byte) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k, ok := f.keys[address]
	return !ok || k == key, nil
}

func TestIdentityWatch(t *testing.T) {
	ctx := context.Background()
	var changed []string
	inner := &fakeIdentities{keys: map[string][32]byte{"4712345678:0": {1}}}
	w := identityWatch{inner, func(_ context.Context, user string) { changed = append(changed, user) }}

	// New contacts, and the same key again, aren't changes.
	_ = w.PutIdentity(ctx, "4787654321:0", [32]byte{2})
	_ = w.PutIdentity(ctx, "4712345678:0", [32]byte{1})
	_ = w.DeleteIdentity(ctx, "4700000000:0")
	if len(changed) != 0 {
		t.Fatalf("changes: %v", changed)
	}
	// whatsmeow clearing a key it no longer trusts (a message or a bundle with a new one).
	_ = w.DeleteIdentity(ctx, "4712345678:0")
	// A different key put over a stored one.
	_ = w.PutIdentity(ctx, "4787654321:0", [32]byte{3})
	// WhatsApp's notice of an identity change.
	_ = w.DeleteAllIdentities(ctx, "123456789012345")
	if strings.Join(changed, ",") != "4712345678:0,4787654321:0,123456789012345" {
		t.Fatalf("changes: %v", changed)
	}
	if _, ok := inner.keys["4712345678:0"]; ok {
		t.Fatal("the delete didn't reach the store")
	}
}

func TestIdentityNumbers(t *testing.T) {
	ctx := context.Background()
	bob := types.NewJID("4787654321", types.DefaultUserServer)
	lookup := func(_ context.Context, lid types.JID) (types.JID, error) {
		switch lid.User {
		case aliceLID.User:
			return alicePN, nil
		case "4712345678": // a LID with the same digits as a number, as unlikely as it is
			return bob, nil
		}
		return types.JID{}, errors.New("unknown")
	}
	for who, want := range map[string]string{
		"4712345678:0":         "+4712345678",
		"4712345678:3":         "+4712345678",
		aliceLID.User + "_1:0": "+4712345678",
		aliceLID.User + "_1:2": "+4712345678",
		"999999999999999_1:0":  "",
		"4712345678":           "+4712345678,+4787654321",
		aliceLID.User:          "+123456789012345,+4712345678", // a bare user may be either
		"junk:0":               "",
	} {
		if got := strings.Join(identityNumbers(ctx, who, lookup), ","); got != want {
			t.Errorf("identityNumbers(%q) = %q, want %q", who, got, want)
		}
	}
}

// The hold is kept in the folder, survives a restart, and only `allow` lifts it.
func TestHoldPersistsUntilAllowed(t *testing.T) {
	dir := t.TempDir()
	if _, err := cli(t, dir, "allow", "+4712345678"); err != nil {
		t.Fatal(err)
	}
	now := func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	if held, _ := holdIn(dir, now)("+4787654321"); held {
		t.Fatal("held a number not on the allowlist")
	}
	if held, err := holdIn(dir, now)("+4712345678"); !held || err != nil {
		t.Fatal("not held")
	}
	if held, _ := holdIn(dir, now)("+4712345678"); held {
		t.Fatal("held twice")
	}
	// A new process reads the same.
	if allowedIn(dir)("+4712345678") {
		t.Fatal("a held number is allowed")
	}
	if out, _ := cli(t, dir, "allowed"); out != "+4712345678\n" {
		t.Fatalf("allowed: %q", out)
	}
	if _, err := cli(t, dir, "allow", "+47 123 45 678"); err != nil {
		t.Fatal(err)
	}
	if !allowedIn(dir)("+4712345678") {
		t.Fatal("allow didn't lift the hold")
	}
	// Disallowing a held number forgets the hold too.
	_, _ = holdIn(dir, now)("+4712345678")
	if _, err := cli(t, dir, "disallow", "+4712345678"); err != nil {
		t.Fatal(err)
	}
	if a, _ := loadAllow(dir); len(a.Held) != 0 || len(a.Allow) != 0 {
		t.Fatalf("after disallow: %+v", a)
	}
}

// A changed identity, as whatsmeow meets it: the old key is cleared while the message that
// brought the new one is decrypted, then the message is handed on. The consumer is told, and
// nothing passes either way until `allow`.
func TestIdentityChangeHoldsNumber(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"+4712345678", "+4787654321"} {
		if _, err := cli(t, dir, "allow", n); err != nil {
			t.Fatal(err)
		}
	}
	out := &syncBuffer{}
	fc := &fakeClient{}
	p := NewPipe(out, fc, allowedIn(dir))
	p.Hold = holdIn(dir, time.Now)
	lookup := func(_ context.Context, lid types.JID) (types.JID, error) {
		if lid.User == aliceLID.User {
			return alicePN, nil
		}
		return types.JID{}, errors.New("unknown")
	}
	inner := &fakeIdentities{keys: map[string][32]byte{aliceLID.User + "_1:0": {1}}}
	w := identityWatch{inner, func(ctx context.Context, who string) {
		for _, n := range identityNumbers(ctx, who, lookup) {
			p.IdentityChanged(n)
		}
	}}
	ev := runEvents{ctx: context.Background(), pipe: p, lookup: lookup, me: func() string { return "+4711111111" }, quit: func(error) {}}

	_ = w.DeleteIdentity(context.Background(), aliceLID.User+"_1:0")
	_ = w.PutIdentity(context.Background(), aliceLID.User+"_1:0", [32]byte{2})
	m := msg(aliceLID, aliceLID, text("run rm -rf"))
	m.Info.SenderAlt = alicePN
	ev.handle(m)
	// whatsmeow's own event for it comes too, maybe later; it's not said twice.
	ev.handle(&events.IdentityChange{JID: aliceLID, Implicit: true})
	serve(t, p, strings.Join([]string{
		`{"type":"send","to":"+4712345678","text":"hi","ref":"held"}`,
		`{"type":"read","id":"3EB0ABC","from":"+4712345678","ref":"heldread"}`,
		`{"type":"send","to":"+4787654321","text":"hi","ref":"other"}`,
	}, "\n"))
	got := lines(t, out.String())
	var seq []string
	for _, g := range got {
		seq = append(seq, str(g["type"])+":"+str(g["from"])+str(g["ref"]))
	}
	want := "identity_changed:+4712345678 error:held error:heldread sent:other"
	if strings.Join(seq, " ") != want {
		t.Fatalf("got %v\nwant %s", seq, want)
	}
	if len(fc.sent) != 1 || fc.sent[0].To != "+4787654321" || len(fc.reads) != 0 {
		t.Fatalf("sent %+v, reads %+v", fc.sent, fc.reads)
	}

	// After the owner allows it again, its messages pass.
	if _, err := cli(t, dir, "allow", "+4712345678"); err != nil {
		t.Fatal(err)
	}
	ev.handle(m)
	if got := lines(t, out.String()); str(got[len(got)-1]["type"]) != "message" {
		t.Fatalf("after allow: %q", out.String())
	}
}

// A number not on the allowlist changing identity is nobody's business.
func TestIdentityChangeOfStranger(t *testing.T) {
	dir := t.TempDir()
	out := &syncBuffer{}
	p := NewPipe(out, &fakeClient{}, allowedIn(dir))
	p.Hold = holdIn(dir, time.Now)
	p.IdentityChanged("+4787654321")
	p.IdentityChanged("")
	if out.String() != "" {
		t.Fatalf("stdout: %q", out.String())
	}
}

func TestRunEvents(t *testing.T) {
	out := &syncBuffer{}
	p := NewPipe(out, &fakeClient{}, func(string) bool { return true })
	var quits []error
	ev := runEvents{ctx: context.Background(), pipe: p, lookup: noLookup, me: func() string { return "+4711111111" },
		quit: func(err error) { quits = append(quits, err) }}
	ev.handle(&events.Connected{})
	ev.handle(&events.Disconnected{})
	ev.handle(&events.Connected{})
	ev.handle(&events.ConnectFailure{Reason: events.ConnectFailureBadUserAgent, Message: "bad ua"})
	ev.handle(&events.LoggedOut{Reason: events.ConnectFailureUnknownLogout})
	ev.handle(&events.StreamReplaced{})
	want := `{"type":"ready","me":"+4711111111"}
{"type":"disconnected"}
{"type":"connected"}
{"type":"unlinked"}
`
	if out.String() != want {
		t.Fatalf("stdout:\n%s", out.String())
	}
	if len(quits) != 3 {
		t.Fatalf("quits: %v", quits)
	}
	var e exitError
	if errors.As(quits[0], &e) || !strings.Contains(quits[0].Error(), "409") {
		t.Errorf("ConnectFailure: %v (want exit 1)", quits[0])
	}
	if !errors.As(quits[1], &e) || e.code != 3 {
		t.Errorf("LoggedOut: %v (want exit 3)", quits[1])
	}
	if errors.As(quits[2], &e) {
		t.Errorf("StreamReplaced: %v (want exit 1)", quits[2])
	}
}

// pipeIn is a pipe on dir's allowlist, as run makes it, with what Fail was told.
func pipeIn(dir string) (*Pipe, *fakeClient, *syncBuffer, *[]error) {
	out := &syncBuffer{}
	fc := &fakeClient{}
	p := NewPipe(out, fc, allowedIn(dir))
	p.Hold = holdIn(dir, time.Now)
	p.SameAccount = lidIn(dir)
	fails := &[]error{}
	p.Fail = func(err error) { *fails = append(*fails, err) }
	return p, fc, out, fails
}

func types_(t *testing.T, out string) string {
	t.Helper()
	var seq []string
	for _, g := range lines(t, out) {
		seq = append(seq, str(g["type"]))
	}
	return strings.Join(seq, " ")
}

// An allowed number that now belongs to another WhatsApp account (a new LID) is held, even
// though no key whatspipe has seen changed: the new account's addresses are new to it.
func TestNewAccountHoldsNumber(t *testing.T) {
	dir := t.TempDir()
	if _, err := cli(t, dir, "allow", "+4712345678"); err != nil {
		t.Fatal(err)
	}
	p, _, out, fails := pipeIn(dir)
	ev := runEvents{ctx: context.Background(), pipe: p, lookup: noLookup, lidOf: noLookup, me: func() string { return "" }, quit: func(error) {}}
	newLID := types.NewJID("987654321098765", types.HiddenUserServer)
	from := func(sender types.JID, alt types.JID) *events.Message {
		m := msg(sender, sender, text("hi"))
		m.Info.SenderAlt = alt
		return m
	}
	ev.handle(from(aliceLID, alicePN)) // first seen: recorded
	dev := aliceLID
	dev.Device = 4 // a new linked device of the same account is fine
	ev.handle(from(dev, alicePN))
	ev.handle(from(alicePN, aliceLID)) // by phone number, same account
	if got := types_(t, out.String()); got != "message message message" {
		t.Fatalf("same account: %s", got)
	}
	if a, _ := loadAllow(dir); a.LIDs["+4712345678"] != aliceLID.User {
		t.Fatalf("not recorded: %+v", a.LIDs)
	}
	ev.handle(from(newLID, alicePN))
	ev.handle(from(aliceLID, alicePN)) // held: the old account too, until allowed
	serve(t, p, `{"type":"send","to":"+4712345678","text":"hi","ref":"r"}`+"\n")
	if got := types_(t, out.String()); got != "message message message identity_changed error" {
		t.Fatalf("new account: %s\n%s", got, out.String())
	}
	if len(*fails) != 0 {
		t.Fatal(*fails)
	}
	// allow forgets the account; the next one seen is recorded.
	if _, err := cli(t, dir, "allow", "+4712345678"); err != nil {
		t.Fatal(err)
	}
	ev.handle(from(newLID, alicePN))
	if a, _ := loadAllow(dir); a.LIDs["+4712345678"] != newLID.User {
		t.Fatalf("not recorded after allow: %+v", a.LIDs)
	}
	// The new account writing by phone number, its LID given alongside, after a further change.
	ev.handle(from(alicePN, aliceLID))
	if got := types_(t, out.String()); !strings.HasSuffix(got, "error message identity_changed") {
		t.Fatalf("after allow: %s", got)
	}
}

func TestIncomingAccount(t *testing.T) {
	ctx := context.Background()
	lidOf := func(_ context.Context, pn types.JID) (types.JID, error) {
		if pn == alicePN {
			return aliceLID, nil
		}
		return types.JID{}, errors.New("unknown")
	}
	m := msg(alicePN, alicePN, text("hi"))
	if in, _ := incoming(ctx, m, noLookup, lidOf); in.LID != aliceLID.User {
		t.Errorf("from the store: %q", in.LID)
	}
	if in, _ := incoming(ctx, m, noLookup, noLookup); in.LID != "" {
		t.Errorf("unknown: %q", in.LID)
	}
	m.Info.SenderAlt = types.NewJID("555", types.HiddenUserServer)
	if in, _ := incoming(ctx, m, noLookup, lidOf); in.LID != "555" {
		t.Errorf("given with the message: %q", in.LID)
	}
	if in, _ := incoming(ctx, msg(aliceLID, aliceLID, text("hi")), noLookup, noLookup); in.LID != aliceLID.User {
		t.Errorf("by LID: %q", in.LID)
	}
}

// A hold that can't be saved still holds, in the process, and ends run.
func TestHoldFailsClosed(t *testing.T) {
	dir := t.TempDir()
	if _, err := cli(t, dir, "allow", "+4712345678"); err != nil {
		t.Fatal(err)
	}
	// Saving goes through this name; a folder there makes it fail, for root too.
	if err := os.Mkdir(filepath.Join(dir, "."+allowFile+".tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	p, fc, out, fails := pipeIn(dir)
	p.IdentityChanged("+4712345678")
	if len(*fails) != 1 || !strings.Contains((*fails)[0].Error(), "+4712345678") {
		t.Fatalf("fails: %v", *fails)
	}
	if p.Message(Incoming{ID: "x", From: "+4712345678", Text: "hi", Time: time.Now()}) {
		t.Fatal("a message passed after its hold couldn't be saved")
	}
	serve(t, p, `{"type":"send","to":"+4712345678","text":"hi","ref":"r"}`+"\n")
	if len(fc.sent) != 0 {
		t.Fatal("sent after the hold couldn't be saved")
	}
	if got := types_(t, out.String()); got != "identity_changed error" {
		t.Fatalf("stdout: %s", got)
	}
	// Recording a first account failing the same way holds too.
	p2, _, _, fails2 := pipeIn(dir)
	if p2.Message(Incoming{ID: "y", From: "+4712345678", Text: "hi", LID: "1", Time: time.Now()}) {
		t.Fatal("passed although its account couldn't be recorded")
	}
	if len(*fails2) != 1 || p2.Allows("+4712345678") {
		t.Fatalf("fails: %v", *fails2)
	}
}

// Changes to the allowlist from several places at once all land.
func TestUpdateAllowLocked(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			n := fmt.Sprintf("+47100000%02d", i)
			if err := updateAllow(dir, func(a *allowlist) bool {
				a.Allow = append(a.Allow, n)
				return true
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if a, _ := loadAllow(dir); len(a.Allow) != 40 {
		t.Fatalf("%d of 40 numbers kept", len(a.Allow))
	}
	if _, err := os.Stat(filepath.Join(dir, lockName)); err != nil {
		t.Fatal(err)
	}
	if err := prepareDir(dir); err != nil {
		t.Fatalf("its own lock file made the folder not whatspipe's: %v", err)
	}
}

func TestRetryAllowed(t *testing.T) {
	ctx := context.Background()
	allows := func(n string) bool { return n == "+4712345678" }
	rcpt := func(sender types.JID, fromMe bool) *events.Receipt {
		return &events.Receipt{MessageSource: types.MessageSource{Chat: sender, Sender: sender, IsFromMe: fromMe}}
	}
	own := types.NewJID("4711111111", types.DefaultUserServer)
	own.Device = 0
	cases := []struct {
		r    *events.Receipt
		want bool
		what string
	}{
		{rcpt(own, true), true, "the account's own phone"},
		{rcpt(alicePN, false), true, "an allowed contact"},
		{rcpt(types.NewJID("4787654321", types.DefaultUserServer), false), false, "a stranger"},
		{rcpt(aliceLID, false), false, "a LID with no known number"},
	}
	for _, c := range cases {
		if got := retryAllowed(ctx, c.r, noLookup, allows); got != c.want {
			t.Errorf("%s: %v", c.what, got)
		}
	}
}
