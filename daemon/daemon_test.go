package daemon

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// connect starts the daemon's handlers behind a test server and opens one connection to it
func connect(t *testing.T) *websocket.Conn {
	t.Helper()
	d := NewDaemon("0", []string{"127.0.0.1"})
	d.registerHandlers()
	server := httptest.NewServer(httpHandler(d))
	t.Cleanup(server.Close)

	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws"
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func send(t *testing.T, conn *websocket.Conn, id, event string, data any) {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteJSON(message{MsgID: id, Event: event, Data: raw}); err != nil {
		t.Fatalf("send %s: %v", event, err)
	}
}

// A file of `size` bytes in a temporary directory
func sourceFile(t *testing.T, size int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.bin")
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The backend asks for the running copies and their progress while a copy reports its own
// progress, all on one connection: every reply must arrive, and the daemon must not panic on
// a concurrent write ("concurrent write to websocket connection" took it down before).
func TestConcurrentRequestsOnOneConnection(t *testing.T) {
	conn := connect(t)
	source := sourceFile(t, 64<<20)
	destination := filepath.Join(t.TempDir(), "copy.bin")

	// 1 MB chunks: 64 progress reports
	send(t, conn, "transfer-1", "copy", map[string]any{
		"sourceFilepath":      source,
		"destinationFilePath": destination,
		"chunkSize":           1,
	})
	const requests = 200
	for i := 0; i < requests; i++ {
		switch i % 3 {
		case 0:
			send(t, conn, fmt.Sprintf("list-%d", i), "list", map[string]any{})
		case 1:
			send(t, conn, fmt.Sprintf("ping-%d", i), "ping", map[string]any{"message": "hi"})
		default:
			send(t, conn, "transfer-1", "progress", map[string]any{"transferID": "transfer-1"})
		}
	}

	// Every reply must be well formed; the copy reports progress in between
	lists, pings := 0, 0
	running := true
	read := func() {
		t.Helper()
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("after %d lists and %d pings: %v", lists, pings, err)
		}
		var msg message
		if json.Unmarshal(raw, &msg) != nil || msg.Event == "" {
			// ping answers with its data alone; "copy not found" once the copy is done
			pings += strings.Count(string(raw), `"message"`)
			return
		}
		switch msg.Event {
		case "list":
			var list struct {
				Processes []string `json:"processes"`
			}
			if err := json.Unmarshal(msg.Data, &list); err != nil {
				t.Fatalf("list is not JSON: %s", msg.Data)
			}
			for _, id := range list.Processes {
				if id != "transfer-1" {
					t.Fatalf("list names %q, not the copy's request ID", id)
				}
			}
			running = len(list.Processes) > 0
			lists++
		case "progress":
			var p struct {
				BytesWritten int64 `json:"bytesWritten"`
				TotalBytes   int64 `json:"totalBytes"`
			}
			if err := json.Unmarshal(msg.Data, &p); err != nil {
				t.Fatalf("progress is not JSON: %s", msg.Data)
			}
			// Never 0 of 0 (which reads as done): a copy is only reported once it has a size
			if msg.MsgID != "transfer-1" || p.TotalBytes != 64<<20 || p.BytesWritten > p.TotalBytes {
				t.Fatalf("progress %+v for %q", p, msg.MsgID)
			}
		}
	}

	// requests 0, 3, 6, ... are lists, 1, 4, 7, ... pings
	wantLists, wantPings := (requests+2)/3, (requests+1)/3
	conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	for lists < wantLists || pings < wantPings {
		read()
	}

	// The copier may skip progress reports (the backend checks the file's size), so the end
	// of the copy is when the list no longer names it
	for running {
		send(t, conn, "list-end", "list", map[string]any{})
		before := lists
		for lists == before {
			read()
		}
		if running {
			time.Sleep(50 * time.Millisecond)
		}
	}

	written, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	original, _ := os.ReadFile(source)
	if string(written) != string(original) {
		t.Fatalf("the copy differs from the source (%d of %d bytes)", len(written), len(original))
	}
}

// A copy that has not reported yet has no progress to give: never 0 of 0 bytes, which the
// backend reads as a finished copy
func TestProgressBeforeTheFirstReport(t *testing.T) {
	d := NewDaemon("0", []string{"127.0.0.1"})
	d.processes["transfer-8"] = &process{}
	d.registerHandlers()
	server := httptest.NewServer(httpHandler(d))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	send(t, conn, "transfer-8", "progress", map[string]any{"transferID": "transfer-8"})
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "copy not found" {
		t.Fatalf("got %s", raw)
	}
}

// The progress of a running copy is asked for as {"transferID": ...} and answered with the
// last progress it reported, under the copy's request ID
func TestProgressOfRunningCopy(t *testing.T) {
	d := NewDaemon("0", nil)
	d.processes["transfer-9"] = &process{}
	d.processes["transfer-9"].last.BytesWritten = 42
	d.processes["transfer-9"].last.TotalBytes = 100

	d.registerHandlers()
	server := httptest.NewServer(httpHandler(d))
	defer server.Close()
	d.allowed_hosts = []string{"127.0.0.1"}
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	send(t, conn, "transfer-9", "progress", map[string]any{"transferID": "transfer-9"})
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var msg message
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatal(err)
	}
	if msg.Event != "progress" || msg.MsgID != "transfer-9" {
		t.Fatalf("got %+v", msg)
	}
	var p struct {
		BytesWritten int64 `json:"bytesWritten"`
		TotalBytes   int64 `json:"totalBytes"`
	}
	if err := json.Unmarshal(msg.Data, &p); err != nil || p.BytesWritten != 42 || p.TotalBytes != 100 {
		t.Fatalf("data %s", msg.Data)
	}
}
