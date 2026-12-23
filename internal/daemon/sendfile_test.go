package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
	"github.com/mehyaa/claude-telegram/internal/update"
)

func pngOf(t *testing.T, w, h int) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSendFile(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	dir := t.TempDir()
	put := func(name string, body []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, body, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	send := func(path, caption string) ipc.Response {
		return h.call(ipc.Request{Op: ipc.OpSendFile, PID: 101, Path: path, Text: caption})
	}

	if r := send(put("shot.png", pngOf(t, 40, 30)), "the login page"); r.As != "photo" {
		t.Fatalf("%+v", r)
	}
	m := h.tg.Next(t)
	if m.Method != "sendPhoto" || m.File != "shot.png" || m.Text != "#1 a\nthe login page" {
		t.Fatalf("%+v", m)
	}
	// A reply to it reaches the session it came from.
	h.known(m.MessageID)
	if o, _ := h.d.origins.get(m.MessageID); o.Session != "aaaa1111" {
		t.Fatalf("it is from %+v", o)
	}

	csv := put("report.csv", []byte("a,b\n1,2\n"))
	if r := send(csv, "totals"); r.As != asked {
		t.Fatalf("%+v", r)
	}
	q := h.expectPrefix(owner, "📎 1 · a wants to send you a file\nreport.csv · 8 B\nin "+shortPath(dir)+"\n\ntotals")
	send(csv, "totals") // asked already
	h.tg.Quiet(t, 100*time.Millisecond)
	h.tapped(q, "📤 Send it")
	if m := h.tg.Next(t); m.Method != "sendDocument" || m.File != "report.csv" || m.Text != "#1 a\ntotals" {
		t.Fatalf("%+v", m)
	}
	h.until("the question says so", func(m fake.Sent) bool { return m.MessageID == q.MessageID && strings.Contains(m.Text, "📤 sent") })
	// Telegram refuses a photo this long, so it is never tried.
	send(put("long.png", pngOf(t, 4, 400)), "")
	if m := h.tg.Next(t); m.Method != "sendDocument" {
		t.Fatalf("%+v", m)
	}
	// One it refuses for another reason goes as a document.
	h.tg.Fail(fake.Failure{Code: 400})
	send(filepath.Join(dir, "shot.png"), "")
	if m := h.tg.Next(t); m.Method != "sendDocument" || m.File != "shot.png" {
		t.Fatalf("%+v", m)
	}
	// A caption too long for a file comes before it.
	send(filepath.Join(dir, "long.png"), strings.Repeat("word ", 300))
	if m := h.tg.Next(t); m.Method != "sendMessage" {
		t.Fatalf("%+v", m)
	}
	if m := h.tg.Next(t); m.Method != "sendDocument" || m.Text != "#1 a" {
		t.Fatalf("%+v", m)
	}
	if log, _ := os.ReadFile(h.paths.AuditFile()); strings.Count(string(log), `"send_file"`) != 6 {
		t.Fatalf("audit log:\n%s", log)
	}
}

func TestFileThatWaits(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	path := filepath.Join(t.TempDir(), "export.zip")
	ask := func(body string) fake.Sent {
		os.WriteFile(path, []byte(body), 0o600)
		h.call(ipc.Request{Op: ipc.OpSendFile, PID: 101, Path: path})
		return h.expectPrefix(owner, "📎 1 · a wants to send you a file\nexport.zip")
	}
	ends := func(q fake.Sent, want string) {
		t.Helper()
		if m := h.tg.Next(t); m.MessageID != q.MessageID || !strings.Contains(m.Text, want) || m.Keyboard != nil {
			t.Fatalf("%+v, want %q", m, want)
		}
		h.tg.Quiet(t, 100*time.Millisecond) // nothing was uploaded
	}
	q := ask("one")
	h.tapped(q, "✖ Don't send")
	ends(q, "not sent")
	h.tapped(q, "📤 Send it")
	ends(q, "isn't waiting any more")

	q = ask("two")
	os.WriteFile(path, []byte("three"), 0o600)
	h.tapped(q, "📤 Send it")
	ends(q, "it has changed since")

	q = ask("four")
	os.WriteFile(path, []byte("-----BEGIN PRIVATE KEY-----"), 0o600)
	h.tapped(q, "📤 Send it")
	ends(q, "holds a private key")

	q = ask("five")
	h.advance(25 * time.Hour)
	h.tapped(q, "📤 Send it")
	ends(q, "more than a day")

	// It waits through a restart.
	q = ask("six")
	h.stop()
	h.start()
	h.tapped(q, "📤 Send it")
	h.until("the file", func(m fake.Sent) bool { return m.Method == "sendDocument" && m.File == "export.zip" })
}

func TestSendFileRefusals(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	old := update.PublicKeyHex
	update.PublicKeyHex = hex.EncodeToString(pub)
	defer func() { update.PublicKeyHex = old }()

	h := newHarness(t).paired().start()
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	os.WriteFile(at("token"), []byte(fake.Token+"\n"), 0o600)
	os.Symlink(at("token"), at("notes.txt"))
	os.WriteFile(at(".env"), []byte("A=1"), 0o600)
	os.Symlink(at(".env"), at("settings.txt"))
	os.WriteFile(at("seed"), []byte("# key\n"+hex.EncodeToString(key.Seed())+"\n"), 0o600)
	os.WriteFile(at("full"), []byte(hex.EncodeToString(key)), 0o600)
	os.WriteFile(at("empty"), nil, 0o600)
	syscall.Mkfifo(at("pipe"), 0o600)
	big, _ := os.Create(at("big"))
	big.Truncate(maxSend + 1)
	big.Close()

	for path, want := range map[string]string{
		at("notes.txt"):    "holds ctg's bot token or release key",
		at("seed"):         "holds ctg's bot token or release key",
		at("full"):         "holds ctg's bot token or release key",
		at("settings.txt"): "holds environment settings",
		at("missing"):      "no such file",
		at("big"):          "over 50 MB",
		at("empty"):        "is empty",
		at("pipe"):         "not a regular file",
		dir:                "not a regular file",
		"notes.txt":        "must be absolute",
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, err := ipc.Call(ctx, h.paths.Socket, ipc.Request{Op: ipc.OpSendFile, Path: path})
		cancel()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
	h.tg.Quiet(t, 100*time.Millisecond)
}
