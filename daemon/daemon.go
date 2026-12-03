package daemon

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"

	"github.com/gorilla/websocket"
	"github.com/tera-insights/ticrypt-file-copy/copy"
)

type daemon struct {
	allowed_hosts []string
	port          string
	listener      *webSocketListener

	// The copies running now, by the ID the client gave the copy request (msg_id: the
	// backend's transfer ID). Handlers run concurrently, so mu guards the map and the
	// progress kept in it.
	mu        sync.Mutex
	processes map[string]*process
}

// A running copy and the last progress it reported
type process struct {
	copier *copy.Copier
	last   copy.Progress
}

// progressMessage is the progress of a copy, as the client reads it
func progressMessage(msgID string, p copy.Progress) message {
	return message{
		MsgID: msgID,
		Event: "progress",
		Data:  json.RawMessage(fmt.Sprintf(`{"bytesWritten": %d, "totalBytes": %d}`, p.BytesWritten, p.TotalBytes)),
	}
}

func NewDaemon(port string, allowed_hosts []string) *daemon {
	daemon := &daemon{
		port:          port,
		listener:      newWebSocketListener(),
		allowed_hosts: allowed_hosts,
		processes:     make(map[string]*process),
	}
	return daemon
}

func (d *daemon) Start() error {
	d.registerHandlers()

	addr := flag.String("addr", "localhost:4242", "http service address")
	err := http.ListenAndServe(*addr, httpHandler(d))
	if err != nil {
		log.Fatal("ListenAndServe: ", err)
	}
	fmt.Println("Shutting Down Deamon")
	return nil
}

func (d *daemon) registerHandlers() {
	d.listener.Register("copy", func(ctx context.Context, data json.RawMessage) {
		conn := ctx.Value("connection").(*safeConn)
		MsgID := ctx.Value("msg_id").(string)
		var copyMsg struct {
			SourceFilepath      string `json:"sourceFilepath"`
			DestinationFilePath string `json:"destinationFilePath"`
			ChunkSize           int    `json:"chunkSize"`
		}
		if err := json.Unmarshal(data, &copyMsg); err != nil {
			log.Printf("error unmarshalling copy message: %s\n", err.Error())
			return
		}
		if copyMsg.SourceFilepath == "" || copyMsg.DestinationFilePath == "" {
			err := conn.WriteMessage(websocket.TextMessage, []byte("sourceFilepath and destinationFilePath are required"))
			if err != nil {
				log.Printf("error writing error message: %s\n", err.Error())
			}
			return
		}
		progress := make(chan copy.Progress)
		copier := copy.NewCopier(copyMsg.SourceFilepath, copyMsg.DestinationFilePath, copyMsg.ChunkSize, progress)
		// Listed (and its progress kept) before the copy starts
		running := &process{copier: copier}
		d.mu.Lock()
		d.processes[MsgID] = running
		d.mu.Unlock()
		defer func() {
			d.mu.Lock()
			delete(d.processes, MsgID)
			d.mu.Unlock()
		}()
		go func() {
			for p := range progress {
				d.mu.Lock()
				running.last = p
				d.mu.Unlock()
				err := conn.WriteJSON(progressMessage(MsgID, p))
				if err != nil {
					log.Printf("error writing progress: %s\n", err.Error())
				}
			}
		}()

		err := copier.Copy(copy.Read, copy.Write)
		if err != nil {
			log.Printf("error copying file: %s\n", err.Error())
		}
	})

	d.listener.Register("benchmark", func(ctx context.Context, data json.RawMessage) {
		conn := ctx.Value("connection").(*safeConn)
		MsgID := ctx.Value("msg_id").(string)
		var copyMsg struct {
			SourceFilepath      string `json:"sourceFilepath"`
			DestinationFilePath string `json:"destinationFilePath"`
			ChunkSize           int    `json:"chunkSize"`
		}
		if err := json.Unmarshal(data, &copyMsg); err != nil {
			log.Printf("error unmarshalling copy message: %s\n", err.Error())
			return
		}
		progress := make(chan copy.Progress)
		if copyMsg.SourceFilepath == "" {
			copyMsg.SourceFilepath = "source"
		}
		if copyMsg.DestinationFilePath == "" {
			copyMsg.DestinationFilePath = "destination"
		}
		copier := copy.NewCopier(copyMsg.SourceFilepath, copyMsg.DestinationFilePath, copyMsg.ChunkSize, progress)

		if err := conn.WriteMessage((websocket.TextMessage), []byte("Starting Benchmark")); err != nil {
			log.Printf("error writing start benchmark message: %s\n", err.Error())
		}

		go func() {
			for stat := range progress {
				if err := conn.WriteJSON(message{
					MsgID: MsgID,
					Event: "progress",
					Data:  json.RawMessage(fmt.Sprintf(`{"bytesWritten": %d, "totalBytes": %d}`, stat.BytesWritten, stat.TotalBytes)),
				}); err != nil {
					log.Printf("error writing progress: %s\n", err.Error())
				}
			}
		}()

		if err := copier.Benchmark(copy.Read, copy.Write); err != nil {
			log.Printf("error benchmarking file: %s\n", err.Error())
			err := conn.WriteMessage((websocket.TextMessage), []byte(fmt.Sprintf("error benchmarking file: %s\n", err.Error())))
			if err != nil {
				log.Printf("error writing error message: %s\n", err.Error())
			}
			return
		}

		if err := conn.WriteMessage((websocket.TextMessage), []byte("Benchmark Complete")); err != nil {
			log.Printf("error writing benchmark complete message: %s\n", err.Error())
		}
	})

	d.listener.Register("ping", func(ctx context.Context, data json.RawMessage) {
		conn := ctx.Value("connection").(*safeConn)
		err := conn.WriteMessage(websocket.TextMessage, data)
		if err != nil {
			log.Printf("error writing pong: %s\n", err.Error())
		}
	})

	d.listener.Register("stop", func(ctx context.Context, data json.RawMessage) {
		conn := ctx.Value("connection").(*safeConn)
		d.Close()
		err := conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		if err != nil {
			log.Printf("error writing close message: %s\n", err.Error())
		}
	})

	// The IDs of the running copies (the msg_id of each copy request), as {"processes": [...]}
	d.listener.Register("list", func(ctx context.Context, data json.RawMessage) {
		conn := ctx.Value("connection").(*safeConn)
		d.mu.Lock()
		ids := make([]string, 0, len(d.processes))
		for id := range d.processes {
			ids = append(ids, id)
		}
		d.mu.Unlock()

		list, err := json.Marshal(struct {
			Processes []string `json:"processes"`
		}{ids})
		if err != nil {
			log.Printf("error encoding list: %s\n", err.Error())
			return
		}
		err = conn.WriteJSON(message{
			MsgID: ctx.Value("msg_id").(string),
			Event: "list",
			Data:  list,
		})
		if err != nil {
			log.Printf("error writing list: %s\n", err.Error())
		}
	})

	// The last progress of a running copy, {"transferID": <msg_id of its copy request>}. The copy
	// goes on reporting its progress by itself; this does not read its progress channel, which
	// would take reports away from that.
	d.listener.Register("progress", func(ctx context.Context, data json.RawMessage) {
		conn := ctx.Value("connection").(*safeConn)
		var request struct {
			TransferID string `json:"transferID"`
		}
		if err := json.Unmarshal(data, &request); err != nil || request.TransferID == "" {
			// Also accepted: the ID alone, as a JSON string
			var id string
			if json.Unmarshal(data, &id) != nil {
				id = string(data)
			}
			request.TransferID = id
		}

		d.mu.Lock()
		running, ok := d.processes[request.TransferID]
		var last copy.Progress
		if ok {
			last = running.last
		}
		d.mu.Unlock()

		// Before its first report a copy has no size yet, and 0 of 0 bytes would read as done
		if !ok || last.TotalBytes == 0 {
			err := conn.WriteMessage(websocket.TextMessage, []byte("copy not found"))
			if err != nil {
				log.Printf("error writing copy not found: %s\n", err.Error())
			}
			return
		}
		err := conn.WriteJSON(progressMessage(request.TransferID, last))
		if err != nil {
			log.Printf("error writing progress: %s\n", err.Error())
		}
	})

	// Ability to cancel a copy
}

// httpHandler serves the daemon's websocket at /ws
func httpHandler(d *daemon) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", d.Serve)
	return mux
}

func (d *daemon) Close() {
	d.listener.Close()
}

var upgrader = websocket.Upgrader{}

func (d *daemon) Serve(w http.ResponseWriter, r *http.Request) {

	if !isHostAllowed(r.RemoteAddr, d.allowed_hosts) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		fmt.Printf("Forbidden request from %s, only %s allowed \n", r.Host, d.allowed_hosts)
		return
	}

	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Println("upgrade:", err)
		return
	}
	defer ws.Close()

	fmt.Printf("Listening for messages on connection to: %s \n", ws.RemoteAddr())
	err = d.listener.Listen(ws)
	if err != nil {
		log.Println("listen:", err)
		return
	}
	fmt.Printf("Connection to %s closed \n", ws.RemoteAddr())
}

func isHostAllowed(host string, allowed_hosts []string) bool {
	for _, allowed_host := range allowed_hosts {
		if strings.Split(host, ":")[0] == allowed_host {
			return true
		}
	}
	return false
}
