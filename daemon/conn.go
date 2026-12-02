package daemon

import (
	"sync"

	"github.com/gorilla/websocket"
)

// safeConn is a websocket connection that several goroutines may write to.
//
// Every request is handled in a goroutine of its own, and a copy reports its progress from
// another one. gorilla/websocket allows one writer at a time and panics on a concurrent write
// ("concurrent write to websocket connection"), which took the whole daemon down when the
// backend's requests came in together. Writes take turns here.
type safeConn struct {
	mu   sync.Mutex
	conn *websocket.Conn
}

func newSafeConn(conn *websocket.Conn) *safeConn {
	return &safeConn{conn: conn}
}

func (c *safeConn) WriteJSON(v any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn.WriteJSON(v)
}

func (c *safeConn) WriteMessage(messageType int, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn.WriteMessage(messageType, data)
}
