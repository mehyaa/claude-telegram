// Package fake is a fake Bot API server for tests and for the faketg
// probe. Callers push the updates a phone would produce and read back what
// the bot sent.
package fake

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/mehyaa/claude-telegram/internal/telegram"
)

// Token is the bot token the fake accepts.
const Token = "123456:fake-token"

// Sent is a sendMessage, editMessageText or deleteMessage call the bot
// made.
type Sent struct {
	Method      string // "sendMessage", "editMessageText" or "deleteMessage"
	ChatID      int64
	MessageID   int64 // the new message's ID, or the edited or deleted one's
	Text        string
	ParseMode   string
	Keyboard    *telegram.InlineKeyboardMarkup
	ForceReply  bool
	Placeholder string
	File        string // sendDocument filename
}

// Buttons returns the callback data of every button, keyed by label.
func (s Sent) Buttons() map[string]string {
	m := map[string]string{}
	if s.Keyboard != nil {
		for _, row := range s.Keyboard.InlineKeyboard {
			for _, b := range row {
				m[b.Text] = b.CallbackData
			}
		}
	}
	return m
}

type Server struct {
	refused atomic.Int32
	URL     string
	close   func()

	mu         sync.Mutex
	updates    []telegram.Update
	nextUpdate int64
	nextMsg    int64
	wake       chan struct{}
	files      map[string][]byte
	sent       chan Sent
	answers    chan string
	failures   []Failure
}

// Failure is how the fake treats one call that sends or edits a message.
// Code 0 drops the connection.
type Failure struct {
	Code       int
	RetryAfter int
}

// Fail makes the next calls that send or edit a message fail, one each.
func (s *Server) Fail(f ...Failure) {
	s.mu.Lock()
	s.failures = append(s.failures, f...)
	s.mu.Unlock()
}

// fails answers a call with the next failure, if one is due.
func (s *Server) fails(w http.ResponseWriter, path string) bool {
	if !strings.HasSuffix(path, "/sendMessage") && !strings.HasSuffix(path, "/editMessageText") && !strings.HasSuffix(path, "/sendDocument") && !strings.HasSuffix(path, "/sendPhoto") {
		return false
	}
	s.mu.Lock()
	if len(s.failures) == 0 {
		s.mu.Unlock()
		return false
	}
	f := s.failures[0]
	s.failures = s.failures[1:]
	s.mu.Unlock()
	if f.Code == 0 {
		panic(http.ErrAbortHandler)
	}
	w.WriteHeader(f.Code)
	json.NewEncoder(w).Encode(map[string]any{
		"ok": false, "error_code": f.Code, "description": "made to fail", "parameters": map[string]any{"retry_after": f.RetryAfter},
	})
	return true
}

// New starts a fake that stops when the test ends.
func New(t testing.TB) *Server {
	s := Start()
	t.Cleanup(s.Close)
	return s
}

// Start starts a fake outside a test; Close stops it.
func Start() *Server {
	s := &Server{
		nextUpdate: 1,
		nextMsg:    1000,
		wake:       make(chan struct{}),
		sent:       make(chan Sent, 256),
		answers:    make(chan string, 256),
	}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	s.URL, s.close = srv.URL, srv.Close
	return s
}

func (s *Server) Close() { s.close() }

// Sent returns the channel of the bot's messages and edits.
func (s *Server) Sent() <-chan Sent { return s.sent }

// Answers returns the channel of the toasts the bot answered taps with.
func (s *Server) Answers() <-chan string { return s.answers }

func (s *Server) push(u telegram.Update) {
	s.mu.Lock()
	u.UpdateID = s.nextUpdate
	s.nextUpdate++
	s.updates = append(s.updates, u)
	close(s.wake)
	s.wake = make(chan struct{})
	s.mu.Unlock()
}

// Send delivers text typed in the private chat chatID, dated now.
func (s *Server) Send(chatID int64, text string) {
	s.SendAt(chatID, "private", text, time.Now())
}

// SendAt delivers text from a chat of the given type with the given date.
func (s *Server) SendAt(chatID int64, chatType, text string, date time.Time) {
	s.mu.Lock()
	id := s.nextMsg
	s.nextMsg++
	s.mu.Unlock()
	s.push(telegram.Update{Message: &telegram.Message{
		MessageID: id,
		Chat:      telegram.Chat{ID: chatID, Type: chatType},
		From:      &telegram.User{ID: chatID},
		Date:      date.Unix(),
		Text:      text,
	}})
}

// Reply delivers text that replies to the bot's message to.
func (s *Server) Reply(chatID, to int64, text string) {
	s.push(telegram.Update{Message: s.reply(chatID, to, text)})
}

// ReplyFile delivers a document that replies to the bot's message to.
func (s *Server) ReplyFile(chatID, to int64, name string, body []byte, caption string) {
	m := s.reply(chatID, to, "")
	s.mu.Lock()
	if s.files == nil {
		s.files = map[string][]byte{}
	}
	id := fmt.Sprintf("reply%d", m.MessageID)
	s.files[id] = body
	s.mu.Unlock()
	m.Caption, m.Document = caption, &telegram.Document{FileID: id, FileName: name, FileSize: int64(len(body))}
	s.push(telegram.Update{Message: m})
}

func (s *Server) reply(chatID, to int64, text string) *telegram.Message {
	s.mu.Lock()
	id := s.nextMsg
	s.nextMsg++
	s.mu.Unlock()
	chat := telegram.Chat{ID: chatID, Type: "private"}
	return &telegram.Message{
		MessageID: id, Chat: chat, From: &telegram.User{ID: chatID}, Date: time.Now().Unix(), Text: text,
		ReplyTo: &telegram.Message{MessageID: to, Chat: chat, From: &telegram.User{ID: 1, IsBot: true}},
	}
}

// File delivers a document to the private chat, and serves its bytes from getFile.
func (s *Server) File(chatID int64, fileID, name string, body []byte, caption string) {
	s.FileSized(chatID, fileID, name, int64(len(body)), body, caption)
}

// FileSized is File with an explicit size. A size over 20 MB is refused
// before the bot downloads, so body may be empty.
func (s *Server) FileSized(chatID int64, fileID, name string, size int64, body []byte, caption string) {
	s.mu.Lock()
	if s.files == nil {
		s.files = map[string][]byte{}
	}
	if body != nil {
		s.files[fileID] = append([]byte(nil), body...)
	}
	id := s.nextMsg
	s.nextMsg++
	s.mu.Unlock()
	s.push(telegram.Update{Message: &telegram.Message{
		MessageID: id,
		Chat:      telegram.Chat{ID: chatID, Type: "private"},
		From:      &telegram.User{ID: chatID},
		Date:      time.Now().Unix(),
		Caption:   caption,
		Document:  &telegram.Document{FileID: fileID, FileName: name, FileSize: size},
	}})
}

// Tap presses the button with this callback data on message messageID.
func (s *Server) Tap(chatID, messageID int64, data string) {
	s.mu.Lock()
	id := s.nextMsg
	s.nextMsg++
	s.mu.Unlock()
	s.push(telegram.Update{CallbackQuery: &telegram.CallbackQuery{
		ID:      fmt.Sprintf("cb%d", id),
		From:    telegram.User{ID: chatID},
		Message: &telegram.Message{MessageID: messageID, Chat: telegram.Chat{ID: chatID, Type: "private"}},
		Data:    data,
	}})
}

// Next waits for the bot's next message or edit.
func (s *Server) Next(t testing.TB) Sent {
	t.Helper()
	select {
	case m := <-s.sent:
		return m
	case <-time.After(3 * time.Second):
		t.Fatal("bot sent nothing within 3s")
		return Sent{}
	}
}

// Quiet fails the test if the bot sends anything within d.
func (s *Server) Quiet(t testing.TB, d time.Duration) {
	t.Helper()
	select {
	case m := <-s.sent:
		t.Fatalf("bot sent %s to %d: %q", m.Method, m.ChatID, m.Text)
	case <-time.After(d):
	}
}

// Answered waits for the bot to answer a button tap and returns the toast.
func (s *Server) Answered(t testing.TB) string {
	t.Helper()
	select {
	case a := <-s.answers:
		return a
	case <-time.After(3 * time.Second):
		t.Fatal("bot answered no button tap within 3s")
		return ""
	}
}

// refusal is why Telegram wouldn't take a message's text, or "".
func refusal(text, mode string) string {
	size := len(utf16.Encode([]rune(text)))
	if mode == "HTML" {
		size = telegram.HTMLSize(text)
		var open []string
		for _, m := range tagRE.FindAllStringSubmatch(text, -1) {
			switch {
			case m[1] == "":
				open = append(open, m[2])
			case len(open) == 0 || open[len(open)-1] != m[2]:
				return "can't parse entities: unexpected end tag " + m[2]
			default:
				open = open[:len(open)-1]
			}
		}
		if len(open) > 0 {
			return "can't parse entities: can't find end tag corresponding to start tag " + open[len(open)-1]
		}
	}
	if size > telegram.MaxText {
		return "message is too long"
	}
	return ""
}

var tagRE = regexp.MustCompile(`<(/?)([a-z]+)[^>]*>`)

// Refused is how many messages were refused for their text.
func (s *Server) Refused() int { return int(s.refused.Load()) }

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if s.fails(w, r.URL.Path) {
		return
	}
	if strings.HasPrefix(r.URL.Path, "/file/bot"+Token+"/files/") {
		id := strings.TrimPrefix(r.URL.Path, "/file/bot"+Token+"/files/")
		s.mu.Lock()
		b := s.files[id]
		s.mu.Unlock()
		if b == nil {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
		return
	}
	if up := map[string]string{"sendDocument": "document", "sendPhoto": "photo"}[path.Base(r.URL.Path)]; up != "" {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			reply(w, http.StatusBadRequest, false, nil, err.Error())
			return
		}
		name := ""
		if f, hdr, err := r.FormFile(up); err == nil {
			name = hdr.Filename
			f.Close()
		}
		chat, _ := strconv.ParseInt(r.FormValue("chat_id"), 10, 64)
		s.mu.Lock()
		id := s.nextMsg
		s.nextMsg++
		s.mu.Unlock()
		s.sent <- Sent{Method: path.Base(r.URL.Path), ChatID: chat, MessageID: id, Text: r.FormValue("caption"), File: name}
		reply(w, http.StatusOK, true, telegram.Message{MessageID: id, Chat: telegram.Chat{ID: chat}}, "")
		return
	}
	method, ok := strings.CutPrefix(r.URL.Path, "/bot"+Token+"/")
	if !ok {
		reply(w, http.StatusUnauthorized, false, nil, "Unauthorized")
		return
	}
	var p struct {
		Offset          int64           `json:"offset"`
		Timeout         int             `json:"timeout"`
		ChatID          int64           `json:"chat_id"`
		MessageID       int64           `json:"message_id"`
		Text            string          `json:"text"`
		ParseMode       string          `json:"parse_mode"`
		ReplyMarkup     json.RawMessage `json:"reply_markup"`
		CallbackQueryID string          `json:"callback_query_id"`
		FileID          string          `json:"file_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		reply(w, http.StatusBadRequest, false, nil, "Bad Request: "+err.Error())
		return
	}
	if why := refusal(p.Text, p.ParseMode); why != "" {
		s.refused.Add(1)
		reply(w, http.StatusBadRequest, false, nil, "Bad Request: "+why)
		return
	}
	kb, force, placeholder := markupOf(p.ReplyMarkup)
	switch method {
	case "getUpdates":
		s.getUpdates(w, r, p.Offset, p.Timeout)
	case "sendMessage":
		s.mu.Lock()
		id := s.nextMsg
		s.nextMsg++
		s.mu.Unlock()
		s.sent <- Sent{Method: method, ChatID: p.ChatID, MessageID: id, Text: p.Text, ParseMode: p.ParseMode, Keyboard: kb, ForceReply: force, Placeholder: placeholder}
		reply(w, http.StatusOK, true, telegram.Message{MessageID: id, Chat: telegram.Chat{ID: p.ChatID, Type: "private"}, Date: time.Now().Unix(), Text: p.Text}, "")
	case "editMessageText":
		s.sent <- Sent{Method: method, ChatID: p.ChatID, MessageID: p.MessageID, Text: p.Text, ParseMode: p.ParseMode, Keyboard: kb, ForceReply: force, Placeholder: placeholder}
		reply(w, http.StatusOK, true, true, "")
	case "deleteMessage":
		s.sent <- Sent{Method: method, ChatID: p.ChatID, MessageID: p.MessageID}
		reply(w, http.StatusOK, true, true, "")
	case "answerCallbackQuery":
		s.answers <- p.Text
		reply(w, http.StatusOK, true, true, "")
	case "setMyCommands":
		reply(w, http.StatusOK, true, true, "")
	case "getFile":
		s.mu.Lock()
		_, ok := s.files[p.FileID]
		s.mu.Unlock()
		if !ok {
			reply(w, http.StatusBadRequest, false, nil, "file not found")
			return
		}
		reply(w, http.StatusOK, true, telegram.File{FileID: p.FileID, FilePath: "files/" + p.FileID}, "")
	default:
		reply(w, http.StatusNotFound, false, nil, "Not Found: method "+method)
	}
}

func (s *Server) getUpdates(w http.ResponseWriter, r *http.Request, offset int64, timeout int) {
	deadline := time.After(time.Duration(timeout) * time.Second)
	for {
		s.mu.Lock()
		var out []telegram.Update
		for _, u := range s.updates {
			if u.UpdateID >= offset {
				out = append(out, u)
			}
		}
		wake := s.wake
		s.mu.Unlock()
		if len(out) > 0 {
			reply(w, http.StatusOK, true, out, "")
			return
		}
		select {
		case <-wake:
		case <-deadline:
			reply(w, http.StatusOK, true, []telegram.Update{}, "")
			return
		case <-r.Context().Done():
			return
		}
	}
}

func markupOf(raw json.RawMessage) (*telegram.InlineKeyboardMarkup, bool, string) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false, ""
	}
	var force struct {
		ForceReply  bool   `json:"force_reply"`
		Placeholder string `json:"input_field_placeholder"`
	}
	if json.Unmarshal(raw, &force) == nil && force.ForceReply {
		return nil, true, force.Placeholder
	}
	var kb telegram.InlineKeyboardMarkup
	if json.Unmarshal(raw, &kb) != nil {
		return nil, false, ""
	}
	return &kb, false, ""
}

func reply(w http.ResponseWriter, status int, ok bool, result any, description string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := map[string]any{"ok": ok}
	if ok {
		body["result"] = result
	} else {
		body["error_code"] = status
		body["description"] = description
	}
	json.NewEncoder(w).Encode(body)
}
