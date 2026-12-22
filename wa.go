package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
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
	// The chat and sender of the messages passed on lately, so a read receipt goes to the
	// addresses the message came from (which can be a LID rather than the phone number).
	seen  map[string][2]types.JID
	order []string
}

const rememberMessages = 1000

func (c *waClient) remember(id string, chat, sender types.JID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string][2]types.JID{}
	}
	if _, ok := c.seen[id]; ok {
		return
	}
	c.seen[id] = [2]types.JID{chat, sender}
	c.order = append(c.order, id)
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

func (c *waClient) MarkRead(ctx context.Context, id, from string) error {
	c.mu.Lock()
	addr, ok := c.seen[id]
	c.mu.Unlock()
	if !ok {
		addr = [2]types.JID{userJID(from), userJID(from)}
	}
	return c.client.MarkRead(ctx, []types.MessageID{id}, time.Now(), addr[0], addr[1])
}

// pnLookup finds the phone number WhatsApp has told this device for a LID.
type pnLookup func(ctx context.Context, lid types.JID) (types.JID, error)

// incoming is m as the pipe takes it: a text (or a media caption) from someone else in a
// one-to-one chat, with the sender's phone number when it's known. Groups, broadcasts, status,
// newsletters, edits, what this account sent itself and everything without text give false.
func incoming(ctx context.Context, m *events.Message, lookup pnLookup) (Incoming, bool) {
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
	in := Incoming{ID: info.ID, Text: text, Media: media, Time: info.Timestamp}
	sender := info.Sender.ToNonAD()
	switch sender.Server {
	case types.DefaultUserServer:
		in.From = "+" + sender.User
	case types.HiddenUserServer:
		if alt := info.SenderAlt.ToNonAD(); alt.Server == types.DefaultUserServer {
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
	client := newClient(device)
	// No network at the start is a disconnection like any other: keep trying.
	client.InitialAutoReconnect = true
	wa := &waClient{client: client}
	pipe := NewPipe(stdout, wa, allowedIn(dir))

	fatal := make(chan error, 1)
	quit := func(err error) {
		select {
		case fatal <- err:
		default:
		}
	}
	stopped := make(chan struct{})
	client.AddEventHandler(func(e any) {
		select {
		case <-stopped:
			return
		default:
		}
		switch v := e.(type) {
		case *events.Message:
			in, ok := incoming(ctx, v, client.Store.LIDs.GetPNForLID)
			if !ok {
				return
			}
			wa.remember(in.ID, v.Info.Chat.ToNonAD(), v.Info.Sender.ToNonAD())
			pipe.Message(in)
		case *events.Connected:
			pipe.Connected(me(client.Store))
		case *events.Disconnected:
			pipe.Disconnected()
		case *events.LoggedOut:
			pipe.Unlinked()
			quit(exitError{3, fmt.Errorf("WhatsApp unlinked this device (%s): run `%s link` again", v.Reason, name)})
		case *events.StreamReplaced:
			quit(fmt.Errorf("another client connected with this link; only one %s can run per store", name))
		case *events.TemporaryBan:
			quit(errors.New(v.String()))
		case *events.ClientOutdated:
			quit(fmt.Errorf("WhatsApp says this client is too old: update %s", name))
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
