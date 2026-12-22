package telegram

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRetry(t *testing.T) {
	const ok = `{"ok":true,"result":{"message_id":7}}`
	for _, c := range []struct {
		name    string
		answers []string // "" drops the connection
		calls   int
		err     bool
	}{
		{"dropped connections", []string{"", "", ok}, 3, false},
		{"Telegram's own error", []string{"502 <html>Bad Gateway</html>", `500 {"ok":false,"error_code":500}`, ok}, 3, false},
		{"a rate limit", []string{`429 {"ok":false,"error_code":429,"parameters":{"retry_after":0}}`, ok}, 2, false},
		{"a bad request", []string{`400 {"ok":false,"error_code":400,"description":"can't parse"}`, ok}, 1, true},
		{"a result that isn't a message", []string{`{"ok":true,"result":"x"}`, ok}, 1, true},
	} {
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a := c.answers[n]
			n++
			if a == "" {
				panic(http.ErrAbortHandler)
			}
			var code int
			if _, err := fmt.Sscanf(a, "%d ", &code); err == nil {
				w.WriteHeader(code)
				a = a[4:]
			}
			w.Write([]byte(a))
		}))
		cl := New(srv.URL, "1:x")
		cl.Backoff = time.Millisecond
		m, err := cl.SendMessage(Retry(context.Background(), make(chan struct{})), 1, "hi", nil)
		if n != c.calls || (err != nil) != c.err || err == nil && m.MessageID != 7 {
			t.Errorf("%s: %d calls, %v, message %d", c.name, n, err, m.MessageID)
		}
		srv.Close()
	}
}

func TestRetryWaitsAsAsked(t *testing.T) {
	var at []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		at = append(at, time.Now())
		if len(at) == 1 {
			w.WriteHeader(429)
			w.Write([]byte(`{"ok":false,"error_code":429,"parameters":{"retry_after":1}}`))
			return
		}
		w.Write([]byte(`{"ok":true,"result":{"message_id":7}}`))
	}))
	defer srv.Close()
	cl := New(srv.URL, "1:x")
	cl.Backoff = time.Millisecond
	if _, err := cl.SendMessage(Retry(context.Background(), make(chan struct{})), 1, "hi", nil); err != nil || len(at) != 2 || at[1].Sub(at[0]) < time.Second {
		t.Fatalf("%v, calls at %v", err, at)
	}
}

func TestRetryStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer srv.Close()
	cl := New(srv.URL, "1:x")
	cl.Backoff = time.Hour
	stop := make(chan struct{})
	time.AfterFunc(50*time.Millisecond, func() { close(stop) })
	start := time.Now()
	_, err := cl.SendMessage(Retry(context.Background(), stop), 1, "hi", nil)
	var ne *netError
	if !errors.As(err, &ne) || time.Since(start) > 5*time.Second {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}
