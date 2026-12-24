package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func tree(t *testing.T, files map[string]string) string {
	root := t.TempDir()
	for name, text := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func space(string) (Space, error) { return Space{Used: 30, Free: 70}, nil }

// Recorded from a workstation, shortened.
var workstation = map[string]string{
	"proc/uptime":      "473163.65 6802699.24",
	"proc/loadavg":     "19.91 31.28 33.99 16/9149 3955046",
	"proc/stat":        "cpu  495557807 50117532 118101985 680269922 139180470 9385795 6786832 0 0 0\ncpu0 1 2 3 4 5 6 7 0 0 0\ncpu1 1 2 3 4 5 6 7 0 0 0\nintr 5",
	"proc/meminfo":     "MemTotal:       64923672 kB\nMemFree:         3914984 kB\nMemAvailable:   21096812 kB\nSwapTotal:      100663284 kB\nSwapFree:       82118076 kB",
	"proc/self/mounts": "/dev/nvme0n1p3 / btrfs rw 0 0\ntmpfs /tmp tmpfs rw 0 0\n/dev/nvme0n1p3 /home-ext btrfs rw 0 0\n/dev/nvme0n1p3 /home-ext/my\\040files btrfs rw 0 0\n/dev/sda1 /home ext4 rw 0 0\n/dev/loop0 /snap/x squashfs ro 0 0\nportal /run/user/1000/doc fuse.portal rw 0 0",

	"sys/class/hwmon/hwmon0/name":        "nvme",
	"sys/class/hwmon/hwmon0/temp1_input": "38850",
	"sys/class/hwmon/hwmon1/name":        "k10temp",
	"sys/class/hwmon/hwmon1/temp1_input": "77000",

	"sys/class/drm/card1/device/gpu_busy_percent":         "7",
	"sys/class/drm/card1/device/mem_info_vram_used":       "1048576",
	"sys/class/drm/card1/device/mem_info_vram_total":      "2097152",
	"sys/class/drm/card1/device/hwmon/hwmon5/temp1_input": "51000",

	// 10 has a cgroup of its own; 20 and 30 share one, so their trees count.
	"proc/10/cgroup": "0::/user.slice/tmux-spawn-a.scope",
	"proc/20/cgroup": "0::/user.slice/tmux-spawn-b.scope",
	"proc/30/cgroup": "0::/user.slice/tmux-spawn-b.scope",
	"sys/fs/cgroup/user.slice/tmux-spawn-a.scope/cpu.stat":    "usage_usec 5000000\nuser_usec 1",
	"sys/fs/cgroup/user.slice/tmux-spawn-a.scope/memory.stat": "anon 4096\nfile 9999",
	"proc/20/stat":   "20 (claude (x) y) S 1 20 20 0 -1 0 0 0 0 0 100 50 0 0 20 0",
	"proc/20/status": "Name:\tclaude\nRssAnon:\t     100 kB",
	"proc/21/stat":   "21 (node) S 20 20 20 0 -1 0 0 0 0 0 10 5 0 0 20 0",
	"proc/21/status": "RssAnon:\t      20 kB",
	"proc/30/stat":   "30 (claude) S 1 30 30 0 -1 0 0 0 0 0 1 1 0 0 20 0",
	"proc/30/status": "RssAnon:\t       7 kB",
}

func TestReadsAWorkstation(t *testing.T) {
	r := &Reader{Root: tree(t, workstation), Window: time.Millisecond, Statfs: space, Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch {
		case name == "nvidia-smi":
			return []byte("NVIDIA GeForce RTX 4070 Ti SUPER, 3, 42.76, 14393, 16376\nTesla X, [N/A], [N/A], 1, 2\n"), nil
		case args[0] == "--user":
			return []byte("app-org.chromium.Chromium-1.scope loaded failed failed x\napp-imsettings\\x2dstart@autostart.service loaded failed failed Input\n"), nil
		}
		return []byte("backup.service loaded failed failed Nightly backup\n" +
			"libpod-healthcheck-ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12-5cf33b5f2add1182.service loaded failed failed x\nab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12-1a2b.service loaded failed failed x\n"), nil
	}}
	in := r.Read([]int{10, 20, 30, 99})
	if in.Up.Round(time.Hour) != 131*time.Hour || in.Temp != 77 {
		t.Errorf("up %v, %v °C", in.Up, in.Temp)
	}
	if in.CPU == nil || in.CPU.Threads != 2 || in.CPU.Load != "19.91 31.28 33.99" {
		t.Errorf("CPU %+v", in.CPU)
	}
	if in.Memory == nil || int(in.Memory.Low()) != 32 || in.Memory.SwapFree != 82118076<<10 {
		t.Errorf("memory %+v", in.Memory)
	}
	want := []Disk{
		{"/dev/nvme0n1p3", []string{"/", "/home-ext", "/home-ext/my files"}, Space{30, 70}},
		{"/dev/sda1", []string{"/home"}, Space{30, 70}},
	}
	if !reflect.DeepEqual(in.Disks, want) {
		t.Errorf("disks %+v", in.Disks)
	}
	gpus := []GPU{
		{"GeForce RTX 4070 Ti SUPER", 3, 43, 14393 << 20, 16376 << 20},
		{"Tesla X", -1, -1, 1 << 20, 2 << 20},
		{"AMD graphics", 7, 51, 1 << 20, 2 << 20},
	}
	if !reflect.DeepEqual(in.GPUs, gpus) {
		t.Errorf("GPUs %+v", in.GPUs)
	}
	if want := []Service{{"backup", false}, {"app-imsettings-start@autostart", true}}; !reflect.DeepEqual(in.Failed, want) {
		t.Errorf("failed %+v", in.Failed)
	}
	if want := map[int]Usage{10: {0, 4096}, 20: {0, 120 << 10}, 30: {0, 7 << 10}}; !reflect.DeepEqual(in.Sessions, want) {
		t.Errorf("sessions %+v", in.Sessions)
	}
}

func TestReadsABareMachine(t *testing.T) {
	r := &Reader{Root: tree(t, nil), Window: time.Millisecond, Run: func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("not found") }}
	in := r.Read([]int{1})
	if in.CPU != nil || in.Memory != nil || in.Temp != 0 || len(in.Disks)+len(in.GPUs)+len(in.Failed)+len(in.Sessions) > 0 {
		t.Errorf("%+v", in)
	}
}

func TestMeasuresUseOverTheWindow(t *testing.T) {
	root := tree(t, workstation)
	put := func(name, text string) { os.WriteFile(filepath.Join(root, name), []byte(text), 0o600) }
	put("proc/stat", "cpu 100 0 0 100 0 0 0 0\ncpu0 1")
	r := &Reader{Root: root, Window: 200 * time.Millisecond}
	go func() {
		time.Sleep(60 * time.Millisecond)
		put("proc/stat", "cpu 130 0 0 170 0 0 0 0\ncpu0 1")
		put("sys/fs/cgroup/user.slice/tmux-spawn-a.scope/cpu.stat", "usage_usec 5400000")
	}()
	cpu, use := r.use([]int{10})
	if cpu.Percent != 30 {
		t.Errorf("CPU %v%%, want 30", cpu.Percent)
	}
	if c := use[10].Cores; c < 1 || c > 2 { // 0.4 s of CPU in 0.2 s, or a little longer
		t.Errorf("session used %v cores, want about 2", c)
	}
}

func TestASlowPartDoesNotHoldUpTheRest(t *testing.T) {
	stuck := make(chan struct{})
	defer close(stuck)
	r := &Reader{
		Root: tree(t, workstation), Window: time.Millisecond, Limit: 100 * time.Millisecond,
		Run: func(ctx context.Context, _ string, _ ...string) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() },
		Statfs: func(p string) (Space, error) {
			if p == "/home" {
				<-stuck
			}
			return Space{1, 1}, nil
		},
	}
	start := time.Now()
	in := r.Read(nil)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("took %v", took)
	}
	if len(in.Disks) != 1 || in.Disks[0].Mounts[0] != "/" || in.Memory == nil {
		t.Errorf("disks %+v, memory %+v", in.Disks, in.Memory)
	}
}
