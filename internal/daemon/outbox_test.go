package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mehyaa/claude-telegram/internal/ipc"
	"github.com/mehyaa/claude-telegram/internal/telegram/fake"
)

// Messages that fail for a reason that passes arrive once, in order.
func TestFailedMessagesAreSentAgain(t *testing.T) {
	h := newHarness(t).paired().start()
	h.register("aaaa1111", 101, "/work/a", "%1")
	h.tg.Fail(fake.Failure{Code: 429, RetryAfter: 1}, fake.Failure{})
	h.add("aaaa1111", "perm:1", ipc.KindPermission, "Bash: one")
	h.add("aaaa1111", "perm:2", ipc.KindPermission, "Bash: two")
	time.Sleep(1200 * time.Millisecond)
	h.expect("🔐 1.1 · a · Bash: one")
	h.expect("🔐 1.2 · a · Bash: two")
	h.tg.Quiet(t, 200*time.Millisecond)

	// One that can't succeed isn't, and doesn't hold up the next.
	h.tg.Fail(fake.Failure{Code: 400})
	h.add("aaaa1111", "perm:3", ipc.KindPermission, "Bash: three")
	h.add("aaaa1111", "perm:4", ipc.KindPermission, "Bash: four")
	h.expect("🔐 1.4 · a · Bash: four")
}

func TestOutboxKeepsPingsInABurst(t *testing.T) {
	o := newOutbox()
	var got strings.Builder
	for i := range 1000 {
		if !o.push(func(context.Context) { got.WriteByte(byte('a' + i%26)) }) {
			t.Fatalf("dropped call %d", i)
		}
	}
	n := 0
	for f := o.pop(); f != nil; f = o.pop() {
		f(context.Background())
		if got.String()[n] != byte('a'+n%26) {
			t.Fatalf("call %d out of order", n)
		}
		n++
	}
	if n != 1000 {
		t.Fatalf("%d calls", n)
	}
}
