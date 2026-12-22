package main

import (
	"encoding/json"
	"log"
	"os"
	"strings"
	"sync"
)

type requestEntry struct {
	Time, Method, Path, Model, Account, Mode, Note string
	Attempts, Status                               int
	Millis                                         int64
}

const requestLimit = 500

var requestMu sync.Mutex
var entries = []requestEntry{}

func safeLabel(v string) string {
	if len(v) > 160 || strings.Contains(v, "sk-") || strings.ContainsAny(v, "\n\r\t") || (key != "" && strings.Contains(v, key)) {
		return "已隐藏"
	}
	return v
}
func recentRequests() []requestEntry {
	requestMu.Lock()
	defer requestMu.Unlock()
	return append([]requestEntry{}, entries...)
}
func loadRequests() {
	b, e := os.ReadFile("requests.json")
	if e == nil {
		var rows []requestEntry
		if json.Unmarshal(b, &rows) == nil {
			entries = rows[:min(len(rows), requestLimit)]
		}
	}
}
func recordRequest(rec requestEntry) {
	requestMu.Lock()
	defer requestMu.Unlock()
	if len(entries) < requestLimit {
		entries = append(entries, requestEntry{})
	}
	copy(entries[1:], entries)
	entries[0] = rec
	data, e := json.Marshal(entries)
	if e == nil {
		e = os.WriteFile("requests.tmp", data, 0600)
	}
	if e == nil {
		e = os.Rename("requests.tmp", "requests.json")
	}
	if e != nil {
		log.Print("请求日志写入失败", e)
	}
}
