package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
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
	"regexp"
	"strings"
	"syscall"

	"github.com/mehyaa/claude-telegram/internal/audit"
	"github.com/mehyaa/claude-telegram/internal/telegram"
	"github.com/mehyaa/claude-telegram/internal/update"
)

const (
	maxSend    = 50 << 20 // what a bot can upload
	maxPhoto   = 10 << 20
	maxCaption = 900 // runes; Telegram takes 1024 units, and the tag is in there too
)

// sendFile sends a file that was read from path to the paired chat, for
// session s or none. It returns how it goes: "photo" or "document".
func (d *Daemon) sendFile(s *session, path string, body []byte, caption string) (as string, err error) {
	if d.holdsSecret(body) {
		d.record("refused", s.tag(), "send_file: "+path+" holds a key of ctg's")
		return "", errors.New("that file holds ctg's bot token or release key")
	}
	name := filepath.Base(path)
	head := ""
	if s != nil {
		head = s.tag()
	}
	caption = strings.TrimSpace(d.mask(s, caption))
	if len([]rune(caption)) > maxCaption {
		d.sendOutbound(caption, s) // too long to go under the file
		caption = ""
	}
	full := strings.TrimSpace(head + "\n" + caption)
	chat, sid, tag := d.chatID, s.id(), s.tag()
	photo := asPhoto(body)
	as = "document"
	if photo {
		as = "photo"
	}
	d.record("send_file", tag, fmt.Sprintf("%s (%s, as a %s)", path, humanSize(uint64(len(body))), as))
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
		d.recordMessage(audit.MessageEntry{Op: "send", MsgID: m.MessageID, Kind: "file", Session: tag, SID: sid, Text: full, Sources: []string{path}})
	})
	return as, nil
}

// readToSend reads a regular file. It is opened once and checked while open, so
// what is checked is what is sent.
func readToSend(path string) ([]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("the path must be absolute")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // a named pipe would wait for a writer
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return nil, fmt.Errorf("can't open %s: %w", path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	switch {
	case err != nil:
		return nil, err
	case !fi.Mode().IsRegular():
		return nil, fmt.Errorf("%s is not a regular file", path)
	case fi.Size() == 0:
		return nil, fmt.Errorf("%s is empty", path)
	case fi.Size() > maxSend:
		return nil, tooBig(path)
	}
	body, err := io.ReadAll(io.LimitReader(f, maxSend+1))
	if err == nil && len(body) > maxSend {
		err = tooBig(path)
	}
	return body, err
}

func tooBig(path string) error {
	return fmt.Errorf("%s is over 50 MB, the most a bot can send", path)
}

var hexKeyRE = regexp.MustCompile(`\b(?:[0-9a-fA-F]{64}|[0-9a-fA-F]{128})\b`)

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
	for _, h := range hexKeyRE.FindAll(body, 1000) {
		raw, _ := hex.DecodeString(string(h))
		if pub.Equal(ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize]).Public()) {
			return true
		}
	}
	return false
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
