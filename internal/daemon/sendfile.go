package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // for the sizes of images
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/mehyaa/claude-telegram/internal/audit"
	"github.com/mehyaa/claude-telegram/internal/secrets"
	"github.com/mehyaa/claude-telegram/internal/telegram"
	"github.com/mehyaa/claude-telegram/internal/update"
)

const (
	maxSend    = 50 << 20 // what a bot can upload
	maxPhoto   = 10 << 20
	maxCaption = 900 // runes; Telegram takes 1024 units, and the tag is in there too
)

// outFile is a file that waits for the owner's tap. Only what identifies it is
// kept: it is read again then, and has to be the same.
type outFile struct {
	ID      string    `json:"id"`
	Session string    `json:"session,omitempty"` // session ID
	Tag     string    `json:"tag,omitempty"`
	Path    string    `json:"path"`
	Sum     string    `json:"sum"`
	Caption string    `json:"caption,omitempty"`
	At      time.Time `json:"at"`
}

const (
	outWait = 24 * time.Hour
	maxOut  = 20
	asked   = "asked" // what sendFile returns for one that waits
)

// loadToSend reads a file and refuses one that holds a secret. It can take a
// while, and doesn't touch what d.mu guards.
func (d *Daemon) loadToSend(path string) ([]byte, error) {
	body, real, err := readToSend(path)
	if err != nil {
		return nil, err
	}
	what := secrets.In(path, body)
	if what == "" {
		what = secrets.In(real, body)
	}
	if d.holdsSecret(body) {
		what = "ctg's bot token or release key"
	}
	if what != "" {
		d.record("refused", "", "send_file: "+path+" holds "+what)
		return nil, fmt.Errorf("refused: %s looks like it holds %s, which must not go through Telegram. Don't send it another way; tell the owner if they need it", path, what)
	}
	return body, nil
}

// sendFile sends a file that was read from path to the paired chat, for
// session s or none. An image goes at once, and anything else once the owner
// has tapped. It returns how it goes: "photo", "document", or asked.
func (d *Daemon) sendFile(s *session, path string, body []byte, caption string) (as string, err error) {
	o := &outFile{Session: s.id(), Tag: s.tag(), Path: path, Caption: strings.TrimSpace(d.mask(s, caption)), At: d.now()}
	if isImage(body) {
		return d.upload(o, body), nil
	}
	o.Sum = sum(body)
	d.st.Outbox = slices.DeleteFunc(d.st.Outbox, func(p *outFile) bool { return d.now().Sub(p.At) > outWait })
	for _, p := range d.st.Outbox {
		if p.Path == o.Path && p.Sum == o.Sum && p.Session == o.Session {
			return asked, nil // the question is there already
		}
	}
	if len(d.st.Outbox) >= maxOut {
		return "", fmt.Errorf("%d files wait for the owner already", maxOut)
	}
	id := make([]byte, 6)
	rand.Read(id)
	o.ID = hex.EncodeToString(id)
	d.st.Outbox = append(d.st.Outbox, o)
	who := "A terminal"
	if s != nil {
		who = s.titled()
	}
	text := fmt.Sprintf("📎 %s wants to send you a file\n%s · %s\nin %s", who, filepath.Base(path), humanSize(uint64(len(body))), shortPath(filepath.Dir(path)))
	if o.Caption != "" {
		text += "\n\n" + telegram.Clip(o.Caption, 500)
	}
	d.record("send_file", o.Tag, path+" waits for a tap")
	d.sendAbout(d.chatID, view{text + "\n\nIt is not uploaded until you tap.", keyboard(row(
		button("📤 Send it", "sf:"+o.ID+":y"), button("✖ Don't send", "sf:"+o.ID+":n"),
	))}, "", origin{Session: o.Session})
	return asked, nil
}

// onSendFile handles the two buttons of a file that waits.
func (d *Daemon) onSendFile(id string, yes bool, msg int64) string {
	i := slices.IndexFunc(d.st.Outbox, func(o *outFile) bool { return o.ID == id })
	if i < 0 {
		d.edit(msg, view{"📎 That file isn't waiting any more.", nil})
		return ""
	}
	o := d.st.Outbox[i]
	d.st.Outbox = slices.Delete(d.st.Outbox, i, i+1)
	head := strings.TrimSpace("📎 " + o.Tag + "\n" + filepath.Base(o.Path))
	switch {
	case !yes:
		d.record("send_file", o.Tag, o.Path+" declined")
		d.edit(msg, view{head + " · not sent", nil})
		return ""
	case d.now().Sub(o.At) > outWait:
		d.edit(msg, view{head + " · not sent: it waited for more than a day. Ask for it again.", nil})
		return ""
	}
	go func() {
		body, err := d.loadToSend(o.Path)
		if err == nil && sum(body) != o.Sum {
			err = errors.New("it has changed since. Ask for it again")
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		if err != nil {
			d.edit(msg, view{head + " · not sent: " + err.Error() + ".", nil})
			return
		}
		d.upload(o, body)
		d.edit(msg, view{head + " · 📤 sent", nil})
	}()
	return "Sending it"
}

func sum(body []byte) string {
	h := sha256.Sum256(body)
	return hex.EncodeToString(h[:])
}

// upload sends the file, and returns how: "photo" or "document".
func (d *Daemon) upload(o *outFile, body []byte) (as string) {
	name, caption := filepath.Base(o.Path), o.Caption
	if len([]rune(caption)) > maxCaption {
		d.sendOutbound(caption, d.byID(o.Session)) // too long to go under the file
		caption = ""
	}
	full := strings.TrimSpace(o.Tag + "\n" + caption)
	chat := d.chatID
	photo := asPhoto(body)
	as = "document"
	if photo {
		as = "photo"
	}
	d.record("send_file", o.Tag, fmt.Sprintf("%s (%s, as a %s)", o.Path, humanSize(uint64(len(body))), as))
	d.send(func(ctx context.Context) {
		var m telegram.Message
		err := errors.New("not a photo")
		if photo {
			m, err = d.tg.SendPhoto(ctx, chat, name, body, full)
		}
		if err != nil { // Telegram is picky about photos, and takes any document
			m, err = d.tg.SendDocument(ctx, chat, name, body, full)
		}
		if err != nil {
			d.noteProblem("telegram: " + err.Error())
			d.cfg.Log.Warn("sending a file", "err", err)
			d.mu.Lock()
			d.reply("Couldn't send you "+name+": "+err.Error()+".", nil)
			d.mu.Unlock()
			return
		}
		d.recordMessage(audit.MessageEntry{Op: "send", MsgID: m.MessageID, Kind: "file", Session: o.Tag, SID: o.Session, Text: full, Sources: []string{o.Path}})
	})
	return as
}

// readToSend reads a regular file. It is opened once and checked while open, so
// what is checked is what is sent. real is where it is, with links followed.
func readToSend(path string) (body []byte, real string, err error) {
	if !filepath.IsAbs(path) {
		return nil, "", errors.New("the path must be absolute")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // a named pipe would wait for a writer
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return nil, "", fmt.Errorf("can't open %s: %w", path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	switch {
	case err != nil:
		return nil, "", err
	case !fi.Mode().IsRegular():
		return nil, "", fmt.Errorf("%s is not a regular file", path)
	case fi.Size() == 0:
		return nil, "", fmt.Errorf("%s is empty", path)
	case fi.Size() > maxSend:
		return nil, "", tooBig(path)
	}
	if real, err = os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd())); err != nil {
		return nil, "", err
	}
	body, err = io.ReadAll(io.LimitReader(f, maxSend+1))
	if err == nil && len(body) > maxSend {
		err = tooBig(path)
	}
	return body, real, err
}

func tooBig(path string) error {
	return fmt.Errorf("%s is over 50 MB, the most a bot can send", path)
}

// holdsSecret looks for the bot's token and the release's private key in a
// file, whatever it is called and however it was reached.
func (d *Daemon) holdsSecret(body []byte) bool {
	if d.cfg.Token != "" && bytes.Contains(body, []byte(d.cfg.Token)) {
		return true
	}
	pub, err := update.CompiledKey()
	if err != nil {
		return false
	}
	for i, raw := range secrets.HexKeys(body) {
		if i == 100000 {
			break // a file of hashes
		}
		if pub.Equal(ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize]).Public()) {
			return true
		}
	}
	return false
}

// isImage reports whether the file is a picture that shows as one.
func isImage(body []byte) bool {
	_, kind, err := image.DecodeConfig(bytes.NewReader(body))
	return err == nil && (kind == "png" || kind == "jpeg")
}

// asPhoto reports whether Telegram takes the image as a photo. Others go as
// documents, and so do GIFs, which it would turn into videos.
func asPhoto(body []byte) bool {
	if len(body) > maxPhoto {
		return false
	}
	switch http.DetectContentType(body) {
	case "image/png", "image/jpeg":
	default:
		return false
	}
	c, _, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || c.Width == 0 || c.Height == 0 {
		return false
	}
	return c.Width+c.Height <= 10000 && c.Width <= 20*c.Height && c.Height <= 20*c.Width
}
