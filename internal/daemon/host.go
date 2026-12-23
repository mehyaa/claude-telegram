package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/mehyaa/claude-telegram/internal/host"
	"github.com/mehyaa/claude-telegram/internal/telegram"
)

// hostProblem is something wrong with the machine the owner is told of once.
type hostProblem struct {
	Text  string    `json:"text"`
	Told  bool      `json:"told,omitempty"` // the ping was sent
	Clear time.Time `json:"clear,omitzero"` // since when it is no longer seen
}

const (
	diskFull  = 90.0 // percent used that raises an alert
	diskClear = 88.0 // percent used below which it is over
	memLow    = 5.0  // percent available
	memClear  = 7.0
	memFor    = 5 * time.Minute  // how long memory must be low
	clearFor  = 10 * time.Minute // how long a service must be up again, so one that flaps pings once
)

// hostLoop looks after the machine.
func (d *Daemon) hostLoop(ctx context.Context) {
	t := time.NewTicker(d.cfg.HostEvery)
	defer t.Stop()
	for {
		d.checkHost()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (d *Daemon) hostOn() bool { return d.st.Prefs.Host == nil || *d.st.Prefs.Host }

// checkHost reads what can raise an alert. CPU load can't: builds and tests
// cause it on purpose.
func (d *Daemon) checkHost() {
	d.mu.Lock()
	on := d.hostOn()
	if !on {
		d.memLowAt = time.Time{}
	}
	d.mu.Unlock()
	if !on {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	disks := d.cfg.Host.Disks(ctx)
	failed, answered := d.cfg.Host.Failed(ctx)
	mem := d.cfg.Host.Memory()

	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.hostOn() {
		return
	}
	now := d.now()
	before, _ := json.Marshal(d.st.Host)
	for _, dk := range disks {
		key := "disk " + dk.Mounts[0]
		text := fmt.Sprintf("💽 %s is %s full, %s left", dk.Mounts[0], pct(dk.Percent()), humanSize(dk.Free))
		switch p := dk.Percent(); {
		case p > diskFull:
			d.hostTrouble(key, text)
		case p < diskClear:
			delete(d.st.Host, key)
		}
	}
	if mem != nil {
		switch low := mem.Low(); {
		case low >= memLow:
			d.memLowAt = time.Time{}
			if low >= memClear {
				delete(d.st.Host, "memory")
			}
		case d.memLowAt.IsZero():
			d.memLowAt = now
		case now.Sub(d.memLowAt) >= memFor:
			d.hostTrouble("memory", fmt.Sprintf("🧠 Memory has been short for 5 minutes: %s of %s available", humanSize(mem.Available), humanSize(mem.Total)))
		}
	}
	if answered {
		down := map[string]bool{}
		for _, s := range failed {
			key := "service " + serviceName(s)
			down[key] = true
			d.hostTrouble(key, "🧩 Service failed: "+serviceName(s))
		}
		for key, p := range d.st.Host {
			switch {
			case !strings.HasPrefix(key, "service ") || down[key]:
			case p.Clear.IsZero():
				p.Clear = now
			case now.Sub(p.Clear) >= clearFor:
				delete(d.st.Host, key)
			}
		}
	}
	d.tellHost()
	if after, _ := json.Marshal(d.st.Host); !bytes.Equal(before, after) {
		d.save()
	}
}

func serviceName(s host.Service) string {
	if s.User {
		return s.Name + " (yours)"
	}
	return s.Name
}

func (d *Daemon) hostTrouble(key, text string) {
	if p := d.st.Host[key]; p != nil {
		p.Clear = time.Time{}
		if !p.Told {
			p.Text = text
		}
		return
	}
	if d.st.Host == nil {
		d.st.Host = map[string]*hostProblem{}
	}
	d.st.Host[key] = &hostProblem{Text: text}
}

// tellHost sends the problems the owner hasn't heard of, in one message. While
// every ping is muted they wait.
func (d *Daemon) tellHost() {
	if d.chatID == 0 || d.st.Mute.All.on(d.now()) {
		return
	}
	var news []string
	for _, p := range d.st.Host {
		if !p.Told && p.Clear.IsZero() {
			news = append(news, p.Text)
			p.Told = true
		}
	}
	if len(news) == 0 {
		return
	}
	slices.Sort(news)
	const most = 15
	if n := len(news) - most; n > 0 {
		news = append(news[:most], fmt.Sprintf("… and %d more", n))
	}
	d.record("host", "", strings.Join(news, "; "))
	d.reply("⚠️ On this machine:\n"+strings.Join(news, "\n"), keyboard(row(button("🖥 Host", "ho:a:n"))))
}

// openHost reads the machine and shows it, in message msg or a new one.
func (d *Daemon) openHost(msg int64) {
	var pids []int
	for _, s := range d.st.Sessions {
		if s.PID > 0 {
			pids = append(pids, s.PID)
		}
	}
	go func() {
		in := d.cfg.Host.Read(pids)
		d.mu.Lock()
		defer d.mu.Unlock()
		v := d.hostView(in)
		if msg == 0 {
			d.sendView(v)
			return
		}
		d.edit(msg, v)
	}()
}

func (d *Daemon) hostView(in host.Info) view {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n🖥 Host · %s", d.header(), d.now().Local().Format("15:04:05"))
	if in.Up >= time.Minute {
		b.WriteString(" · up " + upFor(in.Up))
	}
	b.WriteString("\n")
	if c := in.CPU; c != nil {
		fmt.Fprintf(&b, "CPU %s of %s · load %s", pct(c.Percent), plural(c.Threads, "thread"), c.Load)
		if in.Temp > 0 {
			fmt.Fprintf(&b, " · %.0f °C", in.Temp)
		}
		b.WriteString("\n")
	}
	if m := in.Memory; m != nil {
		fmt.Fprintf(&b, "Memory %s · %s of %s available\n", pct(100-m.Low()), humanSize(m.Available), humanSize(m.Total))
		if m.SwapTotal > 0 {
			used := m.SwapTotal - m.SwapFree
			fmt.Fprintf(&b, "Swap %s · %s of %s used\n", pct(100*float64(used)/float64(m.SwapTotal)), humanSize(used), humanSize(m.SwapTotal))
		}
	}
	for _, g := range in.GPUs {
		b.WriteString("GPU " + g.Name)
		if g.Percent >= 0 {
			fmt.Fprintf(&b, " · %d%%", g.Percent)
		}
		if g.MemoryAll > 0 {
			fmt.Fprintf(&b, " · %s of %s", humanSize(g.MemUsed), humanSize(g.MemoryAll))
		}
		if g.Temp >= 0 {
			fmt.Fprintf(&b, " · %d °C", g.Temp)
		}
		b.WriteString("\n")
	}
	if len(in.Disks) > 0 {
		b.WriteString("\nDisks\n")
	}
	for _, dk := range in.Disks {
		mark := ""
		if dk.Percent() > diskFull {
			mark = "⚠️ "
		}
		fmt.Fprintf(&b, "%s%s · %s · %s free", mark, dk.Mounts[0], pct(dk.Percent()), humanSize(dk.Free))
		if len(dk.Mounts) > 1 {
			b.WriteString(" · also " + strings.Join(dk.Mounts[1:], ", "))
		}
		b.WriteString("\n")
	}
	if len(in.Sessions) > 0 {
		b.WriteString("\nSessions, with what they started\n")
	}
	for _, s := range d.st.Sessions {
		if u, ok := in.Sessions[s.PID]; ok && s.PID > 0 {
			fmt.Fprintf(&b, "%s · %.1f cores · %s\n", s.ref(), u.Cores, humanSize(u.Memory))
		}
	}
	if len(in.Failed) > 0 {
		b.WriteString("\nFailed services\n")
	}
	for _, s := range in.Failed {
		b.WriteString("⚠️ " + serviceName(s) + "\n")
	}
	return view{telegram.Clip(strings.TrimRight(b.String(), "\n"), 4000), keyboard(row(button("↻ Refresh", "ho:a"), button("« Sessions", "l")))}
}

// pct rounds up, as df does.
func pct(p float64) string { return fmt.Sprintf("%.0f%%", math.Ceil(p)) }

func humanSize(n uint64) string {
	f, unit := float64(n), "B"
	for _, u := range []string{"KB", "MB", "GB", "TB"} {
		if f < 1024 {
			break
		}
		f, unit = f/1024, u
	}
	if f < 10 && unit != "B" {
		return fmt.Sprintf("%.1f %s", f, unit)
	}
	return fmt.Sprintf("%.0f %s", f, unit)
}
