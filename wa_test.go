package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

var (
	alicePN  = types.NewJID("4712345678", types.DefaultUserServer)
	aliceLID = types.NewJID("123456789012345", types.HiddenUserServer)
	group    = types.NewJID("120363000000000000", types.GroupServer)
	bcList   = types.NewJID("1700000000", types.BroadcastServer)
)

func text(s string) *waE2E.Message { return &waE2E.Message{Conversation: proto.String(s)} }

func msg(chat, sender types.JID, m *waE2E.Message) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender},
			ID:            "3EB0ABC",
			Timestamp:     time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC),
		},
		Message: m,
	}
}

func noLookup(context.Context, types.JID) (types.JID, error) {
	return types.JID{}, errors.New("unknown")
}

func TestIncomingText(t *testing.T) {
	ctx := context.Background()
	in, ok := incoming(ctx, msg(alicePN, alicePN, text("hi")), noLookup, noLookup)
	if !ok || in.From != "+4712345678" || in.Text != "hi" || in.ID != "3EB0ABC" || in.Media != "" ||
		!in.Time.Equal(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v %v", in, ok)
	}
	// From a device of the sender's other than the phone.
	dev := alicePN
	dev.Device = 3
	if in, ok := incoming(ctx, msg(alicePN, dev, text("hi")), noLookup, noLookup); !ok || in.From != "+4712345678" {
		t.Fatalf("device address: %+v %v", in, ok)
	}
	ext := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("see https://example.com")}}
	if in, ok := incoming(ctx, msg(alicePN, alicePN, ext), noLookup, noLookup); !ok || in.Text != "see https://example.com" {
		t.Fatalf("extended text: %+v %v", in, ok)
	}
}

func TestIncomingCaptions(t *testing.T) {
	ctx := context.Background()
	cases := map[string]*waE2E.Message{
		"image":    {ImageMessage: &waE2E.ImageMessage{Caption: proto.String("cap")}},
		"video":    {VideoMessage: &waE2E.VideoMessage{Caption: proto.String("cap")}},
		"document": {DocumentMessage: &waE2E.DocumentMessage{Caption: proto.String("cap")}},
	}
	for media, m := range cases {
		in, ok := incoming(ctx, msg(alicePN, alicePN, m), noLookup, noLookup)
		if !ok || in.Text != "cap" || in.Media != media {
			t.Errorf("%s: %+v %v", media, in, ok)
		}
	}
}

func TestIncomingLID(t *testing.T) {
	ctx := context.Background()
	// WhatsApp gave the number with the message.
	m := msg(aliceLID, aliceLID, text("hi"))
	m.Info.SenderAlt = alicePN
	if in, ok := incoming(ctx, m, noLookup, noLookup); !ok || in.From != "+4712345678" {
		t.Fatalf("with SenderAlt: %+v %v", in, ok)
	}
	// It told this device before.
	lookup := func(_ context.Context, lid types.JID) (types.JID, error) {
		if lid == aliceLID {
			return alicePN, nil
		}
		return types.JID{}, errors.New("unknown")
	}
	if in, ok := incoming(ctx, msg(aliceLID, aliceLID, text("hi")), lookup, noLookup); !ok || in.From != "+4712345678" {
		t.Fatalf("from the store: %+v %v", in, ok)
	}
	// Not known: no number, which the pipe drops.
	in, ok := incoming(ctx, msg(aliceLID, aliceLID, text("hi")), noLookup, noLookup)
	if ok && in.From != "" {
		t.Fatalf("unknown LID got a number: %+v", in)
	}
	p, _, out := newTestPipe("+4712345678")
	if p.Message(in) || out.String() != "" {
		t.Fatalf("a message with no known number was passed on: %q", out.String())
	}
}

func TestIncomingDropped(t *testing.T) {
	ctx := context.Background()
	fromMe := msg(alicePN, alicePN, text("mine"))
	fromMe.Info.IsFromMe = true
	inGroup := msg(group, alicePN, text("hi all"))
	inGroup.Info.IsGroup = true
	groupNoFlag := msg(group, alicePN, text("hi all"))
	listMsg := msg(bcList, alicePN, text("to my list"))
	listMsg.Info.IsGroup = true
	status := msg(types.StatusBroadcastJID, alicePN, text("my status"))
	newsletter := msg(types.NewJID("120363000000000001", types.NewsletterServer), types.EmptyJID, text("news"))
	edit := msg(alicePN, alicePN, text("edited"))
	edit.IsEdit = true
	cases := map[string]*events.Message{
		"from me":           fromMe,
		"group":             inGroup,
		"group, no IsGroup": groupNoFlag,
		"broadcast list":    listMsg,
		"status":            status,
		"newsletter":        newsletter,
		"edit":              edit,
		"nil message":       msg(alicePN, alicePN, nil),
		"empty text":        msg(alicePN, alicePN, text("")),
		"image, no caption": msg(alicePN, alicePN, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}),
		"audio":             msg(alicePN, alicePN, &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}}),
		"sticker":           msg(alicePN, alicePN, &waE2E.Message{StickerMessage: &waE2E.StickerMessage{}}),
		"reaction": msg(alicePN, alicePN, &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
			Text: proto.String("👍"),
		}}),
		"location": msg(alicePN, alicePN, &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
			Name: proto.String("somewhere"),
		}}),
	}
	for name, m := range cases {
		if in, ok := incoming(ctx, m, noLookup, noLookup); ok {
			t.Errorf("%s: passed as %+v", name, in)
		}
	}
}

// What `run` does on a store that isn't linked: exit 2, and nothing on stdout.
func TestRunNotLinked(t *testing.T) {
	setUmask() // as main does
	dir := t.TempDir()
	var out syncBuffer
	err := run(context.Background(), []string{"--dir", dir, "run"}, nil, &out)
	var e exitError
	if !errors.As(err, &e) || e.code != 2 {
		t.Fatalf("run on an unlinked store: %v", err)
	}
	if out.String() != "" {
		t.Fatalf("stdout: %q", out.String())
	}
	st, err := os.Stat(filepath.Join(dir, deviceFile))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		t.Errorf("device store mode %o", st.Mode().Perm())
	}
}

func TestRemember(t *testing.T) {
	c := &waClient{}
	for i := range rememberMessages + 10 {
		c.Remember(Incoming{ID: fmt.Sprint(i), From: "+4712345678", Source: [2]types.JID{aliceLID, aliceLID}})
	}
	if len(c.seen) != rememberMessages || len(c.order) != rememberMessages {
		t.Fatalf("%d remembered", len(c.seen))
	}
	// A remembered message's receipt goes where it came from.
	last := fmt.Sprint(rememberMessages + 9)
	if src := c.receiptTo(last, "+4712345678"); src.chat != aliceLID || src.sender != aliceLID {
		t.Fatalf("remembered: %+v", src)
	}
	// Forgotten, unknown, or named with another number: to that number's own chat.
	for _, q := range [][2]string{{"0", "+4712345678"}, {"nope", "+4712345678"}, {last, "+4787654321"}} {
		want := userJID(q[1])
		if src := c.receiptTo(q[0], q[1]); src.chat != want || src.sender != want {
			t.Errorf("%v: %+v", q, src)
		}
	}
}
