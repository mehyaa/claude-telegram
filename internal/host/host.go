// Package host reads the health of the machine: CPU, memory, disks, GPUs,
// failed services, and what each session uses. It reads /proc and /sys, and
// runs nvidia-smi and systemctl when they are there. What can't be read is
// left out.
package host

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Reader reads the machine. The zero value reads the real one.
type Reader struct {
	Root   string        // what stands for /, in tests
	Window time.Duration // how long CPU use is measured; 1 s by default
	Limit  time.Duration // how long tools and disks may take; 3 s by default
	// Run runs a tool, and Statfs measures a mounted disk.
	Run    func(ctx context.Context, name string, args ...string) ([]byte, error)
	Statfs func(path string) (Space, error)
}

// Info is one reading. A nil or empty part couldn't be read.
type Info struct {
	Up       time.Duration
	CPU      *CPU
	Temp     float64 // the CPU's, in °C; 0 when there is no sensor
	Memory   *Memory
	Disks    []Disk
	GPUs     []GPU
	Failed   []Service
	Sessions map[int]Usage // by the PID asked for
}

type CPU struct {
	Percent float64 // of all threads
	Threads int
	Load    string // over 1, 5 and 15 minutes
}

type Memory struct{ Total, Available, SwapTotal, SwapFree uint64 }

// Low is the share of memory that is available, in percent.
func (m Memory) Low() float64 { return percent(m.Available, m.Total) }

// Space is what a disk holds. Free is what an ordinary user can still use.
type Space struct{ Used, Free uint64 }

func (s Space) Percent() float64 { return percent(s.Used, s.Used+s.Free) }

// Disk is a mounted device, with every place it is mounted at.
type Disk struct {
	Device string
	Mounts []string
	Space
}

type GPU struct {
	Name               string
	Percent            int // -1 when unknown, as is Temp
	Temp               int
	MemUsed, MemoryAll uint64
}

// Service is a failed systemd service.
type Service struct {
	Name string
	User bool // the user's own, not the system's
}

// Usage is what a session and everything it started use.
type Usage struct {
	Cores  float64
	Memory uint64
}

func percent(part, all uint64) float64 {
	if all == 0 {
		return 0
	}
	return 100 * float64(part) / float64(all)
}

func (r *Reader) path(p string) string { return filepath.Join(cmp.Or(r.Root, "/"), p) }

func (r *Reader) read(p string) string {
	b, _ := os.ReadFile(r.path(p))
	return strings.TrimSpace(string(b))
}

func (r *Reader) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if r.Run != nil {
		return r.Run(ctx, name, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 200 * time.Millisecond
	return cmd.Output()
}

func (r *Reader) limit() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), cmp.Or(r.Limit, 3*time.Second))
}

// Read reads everything, and the use of the sessions with these PIDs.
func (r *Reader) Read(pids []int) Info {
	ctx, cancel := r.limit()
	defer cancel()
	var in Info
	var wg sync.WaitGroup
	wg.Go(func() { in.Disks = r.Disks(ctx) })
	wg.Go(func() { in.Failed, _ = r.Failed(ctx) })
	wg.Go(func() { in.GPUs = append(r.nvidia(ctx), r.amd()...) })
	wg.Go(func() { in.CPU, in.Sessions = r.use(pids) })
	in.Up, in.Temp, in.Memory = r.up(), r.temp(), r.Memory()
	wg.Wait()
	return in
}

func (r *Reader) up() time.Duration {
	first, _, _ := strings.Cut(r.read("proc/uptime"), " ")
	s, _ := strconv.ParseFloat(first, 64)
	return time.Duration(s * float64(time.Second))
}

// Memory is nil when it can't be read.
func (r *Reader) Memory() *Memory {
	kb := map[string]uint64{}
	for l := range strings.Lines(r.read("proc/meminfo")) {
		if f := strings.Fields(l); len(f) >= 2 {
			n, _ := strconv.ParseUint(f[1], 10, 64)
			kb[strings.TrimSuffix(f[0], ":")] = n << 10
		}
	}
	if kb["MemTotal"] == 0 {
		return nil
	}
	return &Memory{kb["MemTotal"], kb["MemAvailable"], kb["SwapTotal"], kb["SwapFree"]}
}

// Disks lists each mounted device once. One that doesn't answer in time, as
// a broken one may not, is left out.
func (r *Reader) Disks(ctx context.Context) []Disk {
	var all []*Disk
	for l := range strings.Lines(r.read("proc/self/mounts")) {
		f := strings.Fields(l)
		if len(f) < 3 || !strings.HasPrefix(f[0], "/dev/") && f[2] != "zfs" || strings.HasPrefix(f[0], "/dev/loop") || f[2] == "iso9660" {
			continue
		}
		mount := unoctal(f[1])
		i := slices.IndexFunc(all, func(d *Disk) bool { return d.Device == f[0] })
		if i < 0 {
			all = append(all, &Disk{Device: f[0], Mounts: []string{mount}})
		} else if !slices.Contains(all[i].Mounts, mount) {
			all[i].Mounts = append(all[i].Mounts, mount)
		}
	}
	statfs := r.Statfs
	if statfs == nil {
		statfs = realStatfs
	}
	type result struct {
		i     int
		space Space
		err   error
	}
	got := make(chan result, len(all))
	for i, d := range all {
		slices.SortFunc(d.Mounts, func(a, b string) int { return cmp.Or(len(a)-len(b), strings.Compare(a, b)) })
		go func() {
			s, err := statfs(d.Mounts[0])
			got <- result{i, s, err}
		}()
	}
	ok := map[int]Space{}
	for range all {
		select {
		case g := <-got:
			if g.err == nil && g.space.Used+g.space.Free > 0 {
				ok[g.i] = g.space
			}
		case <-ctx.Done():
		}
	}
	var out []Disk
	for i, d := range all {
		if s, found := ok[i]; found {
			d.Space = s
			out = append(out, *d)
		}
	}
	slices.SortFunc(out, func(a, b Disk) int { return strings.Compare(a.Mounts[0], b.Mounts[0]) })
	return out
}

func realStatfs(path string) (Space, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return Space{}, err
	}
	size := uint64(s.Bsize)
	return Space{Used: (s.Blocks - s.Bfree) * size, Free: s.Bavail * size}, nil
}

var octalRE = regexp.MustCompile(`\\[0-7]{3}`)

// unoctal reads a path as /proc writes it, with \040 for a space.
func unoctal(s string) string {
	return octalRE.ReplaceAllStringFunc(s, func(m string) string {
		n, _ := strconv.ParseUint(m[1:], 8, 8)
		return string([]byte{byte(n)})
	})
}

var hexRE = regexp.MustCompile(`\\x[0-9a-f]{2}`)

// Podman runs each health check of a container as a service with a new name.
// One that fails is about the container, often one that is still starting.
var healthCheckRE = regexp.MustCompile(`^(?:libpod-healthcheck-)?[0-9a-f]{64}(?:-[0-9a-f]+)?$`)

// Failed lists the failed services, without the health checks of containers. ok is false when systemd didn't answer
// for both the system and the user.
func (r *Reader) Failed(ctx context.Context) (out []Service, ok bool) {
	ok = true
	for _, user := range []bool{false, true} {
		args := []string{"--failed", "--type=service", "--no-legend", "--plain", "--no-pager"}
		if user {
			args = append([]string{"--user"}, args...)
		}
		b, err := r.run(ctx, "systemctl", args...)
		if err != nil {
			ok = false
			continue
		}
		for l := range strings.Lines(string(b)) {
			if f := strings.Fields(l); len(f) > 0 && strings.HasSuffix(f[0], ".service") {
				name := hexRE.ReplaceAllStringFunc(strings.TrimSuffix(f[0], ".service"), func(m string) string {
					n, _ := strconv.ParseUint(m[2:], 16, 8)
					return string([]byte{byte(n)})
				})
				if !healthCheckRE.MatchString(name) {
					out = append(out, Service{name, user})
				}
			}
		}
	}
	return out, ok
}

// temp is the CPU's temperature, from the sensors of its maker.
func (r *Reader) temp() float64 {
	dirs, _ := filepath.Glob(r.path("sys/class/hwmon/hwmon*"))
	for _, want := range []string{"k10temp", "coretemp", "zenpower", "cpu_thermal"} {
		for _, d := range dirs {
			if readFile(d+"/name") == want {
				if c := milli(d + "/temp1_input"); c > 0 {
					return c
				}
			}
		}
	}
	return 0
}

func readFile(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

func milli(p string) float64 {
	n, _ := strconv.ParseFloat(readFile(p), 64)
	return n / 1000
}

func (r *Reader) nvidia(ctx context.Context) (out []GPU) {
	b, err := r.run(ctx, "nvidia-smi", "--query-gpu=name,utilization.gpu,temperature.gpu,memory.used,memory.total", "--format=csv,noheader,nounits")
	if err != nil {
		return nil
	}
	for l := range strings.Lines(string(b)) {
		f := strings.Split(strings.TrimSpace(l), ", ")
		if len(f) != 5 {
			continue
		}
		num := func(s string) int {
			if n, err := strconv.ParseFloat(s, 64); err == nil {
				return int(n + .5)
			}
			return -1 // "[N/A]"
		}
		out = append(out, GPU{
			Name: strings.TrimPrefix(f[0], "NVIDIA "), Percent: num(f[1]), Temp: num(f[2]),
			MemUsed: uint64(max(0, num(f[3]))) << 20, MemoryAll: uint64(max(0, num(f[4]))) << 20,
		})
	}
	return out
}

func (r *Reader) amd() (out []GPU) {
	files, _ := filepath.Glob(r.path("sys/class/drm/card*/device/gpu_busy_percent"))
	for _, f := range files {
		dir := filepath.Dir(f)
		n, err := strconv.Atoi(readFile(f))
		if err != nil {
			continue
		}
		g := GPU{Name: "AMD graphics", Percent: n, Temp: -1}
		g.MemUsed, _ = strconv.ParseUint(readFile(dir+"/mem_info_vram_used"), 10, 64)
		g.MemoryAll, _ = strconv.ParseUint(readFile(dir+"/mem_info_vram_total"), 10, 64)
		if temps, _ := filepath.Glob(dir + "/hwmon/hwmon*/temp1_input"); len(temps) > 0 {
			if c := milli(temps[0]); c > 0 {
				g.Temp = int(c)
			}
		}
		out = append(out, g)
	}
	return out
}

// use measures CPU use over the window: the machine's, and the sessions'.
func (r *Reader) use(pids []int) (*CPU, map[int]Usage) {
	busy, all, threads := r.cpuTime()
	before := r.sessions(pids)
	start := time.Now()
	time.Sleep(cmp.Or(r.Window, time.Second))
	busy2, all2, _ := r.cpuTime()
	after := r.sessions(pids)
	took := time.Since(start).Seconds()

	var cpu *CPU
	if threads > 0 {
		cpu = &CPU{Threads: threads}
		if all2 > all && busy2 >= busy {
			cpu.Percent = percent(busy2-busy, all2-all)
		}
		if f := strings.Fields(r.read("proc/loadavg")); len(f) >= 3 {
			cpu.Load = strings.Join(f[:3], " ")
		}
	}
	out := map[int]Usage{}
	for pid, a := range after {
		u := Usage{Memory: a.memory}
		if b, ok := before[pid]; ok && took > 0 {
			for k, t := range a.cpu {
				if t0, ok := b.cpu[k]; ok && t > t0 {
					u.Cores += (t - t0).Seconds() / took
				}
			}
		}
		out[pid] = u
	}
	return cpu, out
}

func (r *Reader) cpuTime() (busy, all uint64, threads int) {
	for l := range strings.Lines(r.read("proc/stat")) {
		f := strings.Fields(l)
		switch {
		case len(f) > 5 && f[0] == "cpu":
			for i, s := range f[1:min(len(f), 9)] { // guest time is in user time already
				n, _ := strconv.ParseUint(s, 10, 64)
				all += n
				if i != 3 && i != 4 { // idle, iowait
					busy += n
				}
			}
		case len(f) > 0 && strings.HasPrefix(f[0], "cpu"):
			threads++
		}
	}
	return busy, all, threads
}

// sample is what a session has used: CPU time by process, or under "" for
// its whole cgroup, and the memory of its own.
type sample struct {
	cpu    map[string]time.Duration
	memory uint64
}

// sessions samples the sessions. tmux gives each pane a cgroup of its own
// where systemd runs, which also holds what left the process tree and what
// has ended. Elsewhere the process tree has to do.
func (r *Reader) sessions(pids []int) map[int]sample {
	groups, count := map[int]string{}, map[string]int{}
	for _, pid := range pids {
		g := strings.TrimPrefix(r.read("proc/"+strconv.Itoa(pid)+"/cgroup"), "0::")
		if base := filepath.Base(g); strings.HasPrefix(base, "tmux-spawn-") && strings.HasSuffix(base, ".scope") {
			groups[pid] = g
			count[g]++
		}
	}
	out := map[int]sample{}
	var tree map[int]proc
	for _, pid := range pids {
		if g := groups[pid]; g != "" && count[g] == 1 {
			if s, ok := r.cgroup(g); ok {
				out[pid] = s
				continue
			}
		}
		if tree == nil {
			tree = r.procs()
		}
		if _, ok := tree[pid]; ok {
			out[pid] = r.tree(tree, pid)
		}
	}
	return out
}

func (r *Reader) cgroup(g string) (sample, bool) {
	field := func(file, name string) (uint64, bool) {
		for l := range strings.Lines(r.read("sys/fs/cgroup" + g + "/" + file)) {
			if k, v, _ := strings.Cut(strings.TrimSpace(l), " "); k == name {
				n, err := strconv.ParseUint(v, 10, 64)
				return n, err == nil
			}
		}
		return 0, false
	}
	us, ok1 := field("cpu.stat", "usage_usec")
	anon, ok2 := field("memory.stat", "anon")
	return sample{map[string]time.Duration{"": time.Duration(us) * time.Microsecond}, anon}, ok1 && ok2
}

type proc struct {
	parent int
	cpu    time.Duration
}

// procs reads every process. The kernel counts in ticks of 10 ms, whatever
// its own clock.
func (r *Reader) procs() map[int]proc {
	out := map[int]proc{}
	dirs, _ := os.ReadDir(r.path("proc"))
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		stat := r.read("proc/" + d.Name() + "/stat")
		f := strings.Fields(stat[strings.LastIndexByte(stat, ')')+1:])
		if len(f) < 13 {
			continue
		}
		parent, _ := strconv.Atoi(f[1])
		user, _ := strconv.Atoi(f[11])
		sys, _ := strconv.Atoi(f[12])
		out[pid] = proc{parent, time.Duration(user+sys) * 10 * time.Millisecond}
	}
	return out
}

func (r *Reader) tree(all map[int]proc, root int) sample {
	kids := map[int][]int{}
	for pid, p := range all {
		kids[p.parent] = append(kids[p.parent], pid)
	}
	s := sample{cpu: map[string]time.Duration{}}
	seen := map[int]bool{}
	for todo := []int{root}; len(todo) > 0; {
		pid := todo[0]
		todo = todo[1:]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		todo = append(todo, kids[pid]...)
		id := strconv.Itoa(pid)
		s.cpu[id] = all[pid].cpu
		for l := range strings.Lines(r.read("proc/" + id + "/status")) {
			if v, ok := strings.CutPrefix(l, "RssAnon:"); ok {
				n, _ := strconv.ParseUint(strings.Fields(v)[0], 10, 64)
				s.memory += n << 10
			}
		}
	}
	return s
}
