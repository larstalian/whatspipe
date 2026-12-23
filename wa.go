package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mdp/qrterminal/v3"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	_ "github.com/mattn/go-sqlite3"
)

// openDevice opens the device store in dir: the one linked device, or a new one to link.
func openDevice(ctx context.Context, dir string) (*sqlstore.Container, *store.Device, error) {
	// Shown on the phone, under Linked devices.
	store.SetOSInfo(name, [3]uint32{1, 0, 0})
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_DESKTOP.Enum()
	db := filepath.Join(dir, deviceFile)
	container, err := sqlstore.New(ctx, "sqlite3", "file:"+db+"?_foreign_keys=on", waLog.Noop)
	if err != nil {
		return nil, nil, err
	}
	device, err := container.GetFirstDevice(ctx)
	if err != nil {
		_ = container.Close()
		return nil, nil, err
	}
	return container, device, nil
}

// stderrLog is whatsmeow's log, on stderr (its own Stdout logger would mix into the JSON on
// stdout), warnings and errors only.
type stderrLog struct{ module string }

func (l stderrLog) Warnf(msg string, args ...any)  { l.out("WARN", msg, args) }
func (l stderrLog) Errorf(msg string, args ...any) { l.out("ERROR", msg, args) }
func (stderrLog) Infof(string, ...any)             {}
func (stderrLog) Debugf(string, ...any)            {}
func (l stderrLog) Sub(m string) waLog.Logger      { return stderrLog{l.module + "/" + m} }
func (l stderrLog) out(level, msg string, args []any) {
	log.Printf("%s [%s] %s", level, l.module, fmt.Sprintf(msg, args...))
}

func newClient(device *store.Device) *whatsmeow.Client {
	return whatsmeow.NewClient(device, stderrLog{"whatsmeow"})
}

// me is the linked account's number, E.164, or "" when not linked.
func me(d *store.Device) string {
	if d.ID == nil {
		return ""
	}
	return "+" + d.ID.User
}

func cmdLink(ctx context.Context, dir string) error {
	container, device, err := openDevice(ctx, dir)
	if err != nil {
		return err
	}
	defer container.Close()
	if n := me(device); n != "" {
		return fmt.Errorf("already linked to %s; run `%s unlink` first to link another number", n, name)
	}
	client := newClient(device)
	connected := make(chan struct{}, 1)
	client.AddEventHandler(func(e any) {
		if _, ok := e.(*events.Connected); ok {
			select {
			case connected <- struct{}{}:
			default:
			}
		}
	})
	qr, err := client.GetQRChannel(ctx)
	if err != nil {
		return err
	}
	if err := client.Connect(); err != nil {
		return err
	}
	defer client.Disconnect()
	fmt.Println("On the phone: WhatsApp → Settings → Linked devices → Link a device, and scan this:")
	for {
		var item whatsmeow.QRChannelItem
		select {
		case <-ctx.Done():
			return errors.New("stopped before a code was scanned")
		case it, ok := <-qr:
			if !ok {
				return errors.New("linking ended without an answer from WhatsApp")
			}
			item = it
		}
		switch item.Event {
		case whatsmeow.QRChannelEventCode:
			fmt.Println()
			qrterminal.GenerateHalfBlock(item.Code, qrterminal.L, os.Stdout)
			fmt.Println("(A new code comes every 20 seconds or so until one is scanned.)")
		case whatsmeow.QRChannelSuccess.Event:
			// The phone counts the link once this device has connected with its new keys.
			select {
			case <-connected:
			case <-time.After(30 * time.Second):
			case <-ctx.Done():
			}
			fmt.Printf("\nLinked to %s.\n", me(client.Store))
			if a, _ := loadAllow(dir); len(a.Allow) == 0 {
				fmt.Printf("Next, say who may message it: %s allow <number>\n", name)
			}
			return nil
		case whatsmeow.QRChannelTimeout.Event:
			return fmt.Errorf("no code was scanned in time; run `%s link` again", name)
		case whatsmeow.QRChannelClientOutdated.Event:
			return fmt.Errorf("WhatsApp says this client is too old: update %s", name)
		case whatsmeow.QRChannelEventPasskeyRequest:
			// Answering needs a WebAuthn authenticator, which a terminal hasn't got.
			return errors.New("WhatsApp asks for this number's passkey to link it, which a terminal can't give: remove the passkey on the phone (WhatsApp → Settings → Account → Passkeys) and link again")
		case whatsmeow.QRChannelScannedWithoutMultidevice.Event:
			return errors.New("the phone that scanned the code can't link devices: update WhatsApp on it and link again")
		case whatsmeow.QRChannelEventError:
			return fmt.Errorf("linking failed: %v", item.Error)
		default:
			return fmt.Errorf("linking failed: %s", item.Event)
		}
	}
}

// cmdUnlink logs the device out and deletes the device store. The allowlist stays.
func cmdUnlink(ctx context.Context, dir string) error {
	container, device, err := openDevice(ctx, dir)
	if err != nil {
		return err
	}
	n := me(device)
	if n == "" {
		_ = container.Close()
		_ = removeStore(dir)
		fmt.Println("Not linked.")
		return nil
	}
	client := newClient(device)
	client.EnableAutoReconnect = false
	err = client.ConnectContext(ctx)
	if err == nil && client.WaitForConnection(20*time.Second) {
		err = client.Logout(ctx)
	} else if err == nil {
		err = errors.New("couldn't reach WhatsApp")
	}
	client.Disconnect()
	_ = container.Close()
	if rerr := removeStore(dir); rerr != nil {
		return fmt.Errorf("couldn't delete the device store: %v", rerr)
	}
	if err != nil {
		fmt.Printf("Deleted the keys for %s here, but %v: remove the device on the phone too (WhatsApp → Settings → Linked devices).\n", n, err)
		return nil
	}
	fmt.Printf("Unlinked %s and deleted its keys here.\n", n)
	return nil
}

// removeStore deletes the device store and SQLite's files beside it.
func removeStore(dir string) error {
	var errs []error
	for _, f := range []string{deviceFile, deviceFile + "-wal", deviceFile + "-shm", deviceFile + "-journal"} {
		if err := os.Remove(filepath.Join(dir, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// waClient is the Client the pipe uses, on a linked whatsmeow client.
type waClient struct {
	client *whatsmeow.Client

	mu sync.Mutex
	// Where the messages passed on lately came from, so a read receipt goes to the addresses a
	// message came from (which can be a LID rather than the phone number).
	seen  map[string]source
	order []string
}

// source is where a message came from: its sender's number, its chat and sender addresses.
type source struct {
	from         string
	chat, sender types.JID
}

const rememberMessages = 1000

func (c *waClient) Remember(in Incoming) {
	addr, ok := in.Source.([2]types.JID)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string]source{}
	}
	if _, ok := c.seen[in.ID]; ok {
		return
	}
	c.seen[in.ID] = source{in.From, addr[0], addr[1]}
	c.order = append(c.order, in.ID)
	if len(c.order) > rememberMessages {
		delete(c.seen, c.order[0])
		c.order = c.order[1:]
	}
}

func userJID(number string) types.JID {
	return types.NewJID(strings.TrimPrefix(number, "+"), types.DefaultUserServer)
}

func (c *waClient) Send(ctx context.Context, to, text string) (string, error) {
	resp, err := c.client.SendMessage(ctx, userJID(to), &waE2E.Message{Conversation: proto.String(text)})
	if err != nil {
		return "", err
	}
	return resp.ID, nil
}

// MarkRead sends the receipt where the message came from, when it was passed on from that
// number; otherwise to the number's own chat.
func (c *waClient) MarkRead(ctx context.Context, id, from string) error {
	src := c.receiptTo(id, from)
	return c.client.MarkRead(ctx, []types.MessageID{id}, time.Now(), src.chat, src.sender)
}

func (c *waClient) receiptTo(id, from string) source {
	c.mu.Lock()
	defer c.mu.Unlock()
	if src, ok := c.seen[id]; ok && src.from == from {
		return src
	}
	return source{from, userJID(from), userJID(from)}
}

// numberOf is the phone number of an address: its own for a phone-number address, the one
// WhatsApp told this device for a LID, or "".
func numberOf(ctx context.Context, jid types.JID, lookup pnLookup) string {
	jid = jid.ToNonAD()
	switch jid.Server {
	case types.DefaultUserServer:
		return "+" + jid.User
	case types.HiddenUserServer:
		if pn, err := lookup(ctx, jid); err == nil && pn.Server == types.DefaultUserServer {
			return "+" + pn.User
		}
	}
	return ""
}

// identityWatch wraps the device's identity store to see a contact's identity key change as
// it happens: whatsmeow (trusting the new key, as it does by default) deletes the old key, or
// all of a number's keys on WhatsApp's notice of a change, before it decrypts the message the
// new key came with. So changed runs before that message is handed on.
type identityWatch struct {
	store.IdentityStore
	// who is a Signal address ("4712345678:0", "123456789012345_1:0"), or a bare user when
	// WhatsApp named only that.
	changed func(ctx context.Context, who string)
}

func (w identityWatch) PutIdentity(ctx context.Context, address string, key [32]byte) error {
	// Replacing a different key: a change, whichever way it came.
	if trusted, err := w.IdentityStore.IsTrustedIdentity(ctx, address, key); err == nil && !trusted {
		w.changed(ctx, address)
	}
	return w.IdentityStore.PutIdentity(ctx, address, key)
}

func (w identityWatch) DeleteIdentity(ctx context.Context, address string) error {
	// A key is stored when the zero key isn't trusted for the address.
	if trusted, err := w.IdentityStore.IsTrustedIdentity(ctx, address, [32]byte{}); err == nil && !trusted {
		w.changed(ctx, address)
	}
	return w.IdentityStore.DeleteIdentity(ctx, address)
}

func (w identityWatch) DeleteAllIdentities(ctx context.Context, user string) error {
	w.changed(ctx, user)
	return w.IdentityStore.DeleteAllIdentities(ctx, user)
}

// identityNumbers are the phone numbers who (as identityWatch gives it) can be: "4712345678:0"
// is +4712345678, "123456789012345_1:0" a LID with the number WhatsApp told this device for
// it, and a bare user either.
func identityNumbers(ctx context.Context, who string, lookup pnLookup) []string {
	user, _, hasDevice := strings.Cut(who, ":")
	user, agent, hasAgent := strings.Cut(user, "_")
	var out []string
	if !hasAgent {
		if n, err := normalizeNumber("+" + user); err == nil {
			out = append(out, n)
		}
	}
	if hasAgent && agent == "1" || !hasDevice {
		if n := numberOf(ctx, types.NewJID(user, types.HiddenUserServer), lookup); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// pnLookup finds the phone number WhatsApp has told this device for a LID.
type pnLookup func(ctx context.Context, lid types.JID) (types.JID, error)

// incoming is m as the pipe takes it: a text (or a media caption) from someone else in a
// one-to-one chat, with the sender's phone number when it's known. Groups, broadcasts, status,
// newsletters, edits, what this account sent itself and everything without text give false.
//
// lookup finds the phone number WhatsApp told this device for a LID, lidOf the LID for a phone
// number.
func incoming(ctx context.Context, m *events.Message, lookup, lidOf pnLookup) (Incoming, bool) {
	info := m.Info
	if m.Message == nil || m.IsEdit || info.IsFromMe || info.IsGroup {
		return Incoming{}, false
	}
	if s := info.Chat.Server; s != types.DefaultUserServer && s != types.HiddenUserServer {
		return Incoming{}, false
	}
	text, media := messageText(m.Message)
	if text == "" {
		return Incoming{}, false
	}
	in := Incoming{
		ID: info.ID, Text: text, Media: media, Time: info.Timestamp,
		Source: [2]types.JID{info.Chat.ToNonAD(), info.Sender.ToNonAD()},
	}
	sender := info.Sender.ToNonAD()
	alt := info.SenderAlt.ToNonAD()
	switch sender.Server {
	case types.DefaultUserServer:
		in.From = "+" + sender.User
		if alt.Server == types.HiddenUserServer {
			in.LID = alt.User
		} else if lidOf != nil {
			if lid, err := lidOf(ctx, sender); err == nil && lid.Server == types.HiddenUserServer {
				in.LID = lid.User
			}
		}
	case types.HiddenUserServer:
		in.LID = sender.User
		if alt.Server == types.DefaultUserServer {
			in.From = "+" + alt.User
		} else if lookup != nil {
			if pn, err := lookup(ctx, sender); err == nil && pn.Server == types.DefaultUserServer {
				in.From = "+" + pn.User
			}
		}
	}
	return in, true
}

// messageText is a message's text: plain, extended (with a link preview or a quote), or the
// caption of an image, video or document, naming which.
func messageText(m *waE2E.Message) (text, media string) {
	switch {
	case m.GetConversation() != "":
		return m.GetConversation(), ""
	case m.GetExtendedTextMessage().GetText() != "":
		return m.GetExtendedTextMessage().GetText(), ""
	case m.GetImageMessage().GetCaption() != "":
		return m.GetImageMessage().GetCaption(), "image"
	case m.GetVideoMessage().GetCaption() != "":
		return m.GetVideoMessage().GetCaption(), "video"
	case m.GetDocumentMessage().GetCaption() != "":
		return m.GetDocumentMessage().GetCaption(), "document"
	case m.GetDocumentWithCaptionMessage().GetMessage().GetDocumentMessage().GetCaption() != "":
		return m.GetDocumentWithCaptionMessage().GetMessage().GetDocumentMessage().GetCaption(), "document"
	}
	return "", ""
}

// exitError ends the program with a code of its own.
type exitError struct {
	code int
	err  error
}

func (e exitError) Error() string { return e.err.Error() }

// cmdRun is the pipe: WhatsApp messages out on stdout, requests in on stdin, until stdin ends,
// a signal, or WhatsApp ends the link.
func cmdRun(ctx context.Context, dir string, stdin io.Reader, stdout io.Writer) error {
	container, device, err := openDevice(ctx, dir)
	if err != nil {
		return err
	}
	defer container.Close()
	if me(device) == "" {
		return exitError{2, fmt.Errorf("not linked: run `%s link` first", name)}
	}
	if a, err := loadAllow(dir); err == nil && len(a.Allow) == 0 {
		log.Printf("the allowlist is empty, so no messages are passed on and none can be sent: %s allow <number>", name)
	}
	var pipe *Pipe
	lookup := device.LIDs.GetPNForLID
	device.Identities = identityWatch{device.Identities, func(ctx context.Context, who string) {
		for _, n := range identityNumbers(ctx, who, lookup) {
			pipe.IdentityChanged(n)
		}
	}}
	client := newClient(device)
	// No network at the start is a disconnection like any other: keep trying.
	client.InitialAutoReconnect = true
	wa := &waClient{client: client}
	pipe = NewPipe(stdout, wa, allowedIn(dir))
	pipe.Hold = holdIn(dir, time.Now)
	pipe.SameAccount = lidIn(dir)
	client.PreRetryCallback = func(r *events.Receipt, _ types.MessageID, _ int, _ *waE2E.Message) bool {
		return retryAllowed(ctx, r, lookup, pipe.Allows)
	}

	fatal := make(chan error, 1)
	quit := func(err error) {
		select {
		case fatal <- err:
		default:
		}
	}
	pipe.Fail = quit
	stopped := make(chan struct{})
	ev := runEvents{ctx: ctx, pipe: pipe, lookup: lookup, lidOf: device.LIDs.GetLIDForPN, me: func() string { return me(client.Store) }, quit: quit}
	client.AddEventHandler(func(e any) {
		select {
		case <-stopped:
		default:
			ev.handle(e)
		}
	})
	if err := client.Connect(); err != nil {
		return err
	}
	defer func() {
		close(stopped)
		client.Disconnect()
	}()

	done := make(chan error, 1)
	go func() { done <- pipe.Serve(ctx, stdin) }()
	select {
	case <-ctx.Done():
		return nil
	case err := <-done:
		if err != nil {
			return fmt.Errorf("reading stdin: %w", err)
		}
		return nil
	case err := <-fatal:
		return err
	}
}

// runEvents is what run does with whatsmeow's events. quit ends run with its error.
type runEvents struct {
	ctx    context.Context
	pipe   *Pipe
	lookup pnLookup
	lidOf  pnLookup
	me     func() string
	quit   func(error)
}

func (r runEvents) handle(e any) {
	switch v := e.(type) {
	case *events.Message:
		if in, ok := incoming(r.ctx, v, r.lookup, r.lidOf); ok {
			r.pipe.Message(in)
		}
	case *events.IdentityChange:
		// identityWatch has seen the changes whatsmeow acts on already; this is for any other.
		r.pipe.IdentityChanged(numberOf(r.ctx, v.JID, r.lookup))
	case *events.Connected:
		r.pipe.Connected(r.me())
	case *events.Disconnected:
		r.pipe.Disconnected()
	case *events.LoggedOut:
		// Also a ban (406) or a locked account (403); whatsmeow has deleted the device store.
		r.pipe.Unlinked()
		r.quit(exitError{3, fmt.Errorf("WhatsApp unlinked this device (%s): run `%s link` again", v.Reason, name)})
	case *events.StreamReplaced:
		r.quit(fmt.Errorf("another client connected with this link; only one %s can run per store", name))
	case *events.TemporaryBan:
		r.quit(errors.New(v.String()))
	case *events.ConnectFailure:
		// A refusal whatsmeow doesn't know; it won't reconnect after it.
		r.quit(fmt.Errorf("WhatsApp refused the connection (%s): %s", v.Reason, v.Message))
	case *events.ClientOutdated:
		r.quit(fmt.Errorf("WhatsApp says this client is too old: update %s", name))
	}
}

// retryAllowed says whether a phone asking for a message again gets it: the account's own
// devices do (they keep a copy of what it sent), a contact only while its number is allowed
// and not held.
func retryAllowed(ctx context.Context, r *events.Receipt, lookup pnLookup, allows func(string) bool) bool {
	if r.IsFromMe {
		return true
	}
	n := numberOf(ctx, r.Sender, lookup)
	return n != "" && allows(n)
}
