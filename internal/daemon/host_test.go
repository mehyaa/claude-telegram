package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/host"
)

// machine is a made-up computer whose readings a test changes.
type machine struct {
	mu     sync.Mutex
	root   string
	disk   float64 // percent used
	failed string  // systemctl's lines for the system's services
	broken bool    // systemctl doesn't answer
}

func (m *machine) set(f func()) { m.mu.Lock(); f(); m.mu.Unlock() }

func (m *machine) memory(available int) {
	os.WriteFile(filepath.Join(m.root, "proc/meminfo"), fmt.Appendf(nil, "MemTotal: 100000 kB\nMemAvailable: %d kB\nSwapTotal: 0 kB\nSwapFree: 0 kB\n", available*1000), 0o600)
}

func onMachine(t *testing.T) (*harness, *machine) {
	m := &machine{root: t.TempDir(), disk: 50}
	os.MkdirAll(filepath.Join(m.root, "proc/self"), 0o700)
	os.WriteFile(filepath.Join(m.root, "proc/self/mounts"), []byte("/dev/sda1 /data ext4 rw 0 0\n"), 0o600)
	m.memory(50)
	h := newHarness(t).paired()
	h.cfgEdit = func(c *Config) {
		c.Host = &host.Reader{
			Root: m.root, Window: time.Millisecond,
			Statfs: func(string) (host.Space, error) {
				m.mu.Lock()
				defer m.mu.Unlock()
				used := uint64(m.disk * 10)
				return host.Space{Used: used << 30, Free: (1000 - used) << 30}, nil
			},
			Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
				m.mu.Lock()
				defer m.mu.Unlock()
				if name != "systemctl" || m.broken {
					return nil, fmt.Errorf("no %s", name)
				}
				if args[0] == "--user" {
					return nil, nil
				}
				return []byte(m.failed), nil
			},
		}
	}
	return h, m
}

func (h *harness) calm() { h.t.Helper(); h.d.checkHost(); h.tg.Quiet(h.t, 100*time.Millisecond) }

const backupFailed = "backup.service loaded failed failed Nightly backup\n"

func TestHostAlertsOncePerProblem(t *testing.T) {
	h, m := onMachine(t)
	h.start()
	h.calm()

	m.set(func() { m.disk = 91 })
	h.d.checkHost()
	h.expect("⚠️ On this machine:\n💽 /data is 91% full, 90 GB left")
	h.calm()
	m.set(func() { m.disk = 89 }) // not clear of the limit yet
	h.calm()
	m.set(func() { m.disk = 91 })
	h.calm()
	m.set(func() { m.disk = 80 })
	h.calm()
	m.set(func() { m.disk = 95 })
	h.d.checkHost()
	h.expect("⚠️ On this machine:\n💽 /data is 95% full, 50 GB left")
}

func TestHostAlertsWhenMemoryStaysShort(t *testing.T) {
	h, m := onMachine(t)
	h.start()
	m.memory(4)
	h.calm()
	h.advance(4 * time.Minute)
	h.calm()
	m.memory(6) // a moment of relief starts the five minutes over
	h.calm()
	m.memory(4)
	h.advance(2 * time.Minute)
	h.calm()
	h.advance(5 * time.Minute)
	h.d.checkHost()
	h.expectPrefix(owner, "⚠️ On this machine:\n🧠 Memory has been short for 5 minutes")
	h.advance(time.Hour)
	h.calm()
}

func TestHostAlertsWhenAServiceFails(t *testing.T) {
	h, m := onMachine(t)
	h.start()
	m.set(func() { m.failed = backupFailed })
	h.d.checkHost()
	h.expect("⚠️ On this machine:\n🧩 Service failed: backup")

	// One that flaps, or a systemctl that doesn't answer, is not news.
	m.set(func() { m.failed = "" })
	h.calm()
	h.advance(5 * time.Minute)
	m.set(func() { m.failed = backupFailed })
	h.calm()
	m.set(func() { m.broken = true })
	h.calm()
	h.advance(time.Hour)
	h.calm()
	m.set(func() { m.broken = false })
	h.calm()

	m.set(func() { m.failed = "" })
	h.calm()
	h.advance(11 * time.Minute)
	h.calm()
	m.set(func() { m.failed = backupFailed })
	h.d.checkHost()
	h.expect("⚠️ On this machine:\n🧩 Service failed: backup")
}

func TestHostListsOldProblemsOnceAcrossRestarts(t *testing.T) {
	h, m := onMachine(t)
	m.disk, m.failed = 95, backupFailed
	h.start()
	h.expect("⚠️ On this machine:\n💽 /data is 95% full, 50 GB left\n🧩 Service failed: backup")
	h.stop()
	h.start()
	h.calm()
}

func TestHostAlertsSwitchAndMute(t *testing.T) {
	h, m := onMachine(t)
	h.start()
	h.tg.Send(owner, "/settings")
	menu := h.tg.Next(t)
	if !strings.Contains(menu.Text, "Host alerts: on") {
		t.Fatalf("settings say %q", menu.Text)
	}
	h.tg.Tap(owner, menu.MessageID, "sg:a:h")
	h.tg.Answered(t)
	if e := h.tg.Next(t); !strings.Contains(e.Text, "Host alerts: off") {
		t.Fatalf("settings say %q", e.Text)
	}
	m.set(func() { m.disk, m.failed = 95, backupFailed })
	m.memory(1)
	h.calm()
	h.advance(time.Hour)
	h.calm()

	// Muted, they wait.
	h.tg.SendAt(owner, "private", "/mute", h.clock())
	h.tg.Next(t)
	h.tg.Tap(owner, menu.MessageID, "sg:a:h")
	h.tg.Answered(t)
	h.tg.Next(t)
	h.calm()
	h.tg.SendAt(owner, "private", "/unmute", h.clock())
	h.tg.Next(t)
	h.d.checkHost()
	h.expectPrefix(owner, "⚠️ On this machine:\n💽 /data is 95% full")
}

func TestHostView(t *testing.T) {
	h, m := onMachine(t)
	m.failed = backupFailed
	for name, text := range map[string]string{
		"proc/uptime": "259300.5 1.0", "proc/loadavg": "1.00 2.00 3.00 1/2 3", "proc/stat": "cpu 1 0 1 8 0 0 0 0 0 0\ncpu0 1 0 1 8 0 0 0 0 0 0",
		"proc/101/stat": "101 (claude) S 1 1 1 0 0 0 0 0 0 0 5 5 0 0", "proc/101/status": "RssAnon:\t 204800 kB",
	} {
		p := filepath.Join(m.root, name)
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte(text), 0o600)
	}
	h.start()
	alert := h.expect("⚠️ On this machine:\n🧩 Service failed: backup")
	h.register("aaaa1111", 101, "/work/api", "%1")
	h.tg.Send(owner, "/host")
	v := h.tg.Next(t)
	for _, want := range []string{"up 3d", "CPU 0% of 1 thread · load 1.00 2.00 3.00", "Memory 50%", "/data · 50% · 500 GB free", "1 api · 0.0 cores · 200 MB", "Failed services\n⚠️ backup"} {
		if !strings.Contains(v.Text, want) {
			t.Errorf("no %q in:\n%s", want, v.Text)
		}
	}
	for _, not := range []string{"Swap", "GPU", "°C"} {
		if strings.Contains(v.Text, not) {
			t.Errorf("%q in:\n%s", not, v.Text)
		}
	}
	m.set(func() { m.disk = 70 })
	h.tg.Tap(owner, v.MessageID, "ho:a")
	h.tg.Answered(t)
	if e := h.tg.Next(t); e.MessageID != v.MessageID || !strings.Contains(e.Text, "/data · 70%") {
		t.Errorf("refreshed: %+v", e)
	}
	h.tg.Tap(owner, alert.MessageID, "ho:a:n")
	h.tg.Answered(t)
	if e := h.tg.Next(t); e.MessageID == alert.MessageID {
		t.Error("the alert was replaced")
	}
}
