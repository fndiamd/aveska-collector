// Command faketelegram stands in for the Telegram Bot API in the
// integration test. It answers getMe and sendMessage and appends every
// message to a file as one JSON line: {"chat":"...","text":"..."}.
package main

import (
	"encoding/json"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:9000", "alamat")
	out := flag.String("out", "/var/log/faketelegram.jsonl", "file pesan")
	flag.Parse()
	var mu sync.Mutex
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getMe") {
			io.WriteString(w, `{"ok":true,"result":{"id":1,"is_bot":true,"username":"aveska_it_bot"}}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/sendMessage") {
			http.NotFound(w, r)
			return
		}
		var req struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"ok":false,"description":"bad json"}`)
			return
		}
		line, _ := json.Marshal(map[string]string{"chat": req.ChatID, "text": req.Text})
		mu.Lock()
		f, err := os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err == nil {
			f.Write(append(line, '\n'))
			f.Close()
		}
		mu.Unlock()
		io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
	})
	log.Fatal(http.ListenAndServe(*addr, nil))
}
