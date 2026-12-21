package jump

import (
	"sync"
	"time"
)

type ActivityEntry struct {
	Time   string `json:"time"`
	Kind   string `json:"kind"`
	Client string `json:"client,omitempty"`
	Host   string `json:"host,omitempty"`
	Detail string `json:"detail,omitempty"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
}

type ActivityCounters struct {
	DotQueries int64 `json:"dotQueries"`
	SniConns   int64 `json:"sniConnections"`
	Rejected   int64 `json:"rejected"`
	Forwarded  int64 `json:"forwarded"`
}

type activityLog struct {
	mu       sync.Mutex
	entries  []ActivityEntry
	seq      int64
	counters ActivityCounters
}

func newActivityLog() *activityLog {
	return &activityLog{}
}

func (a *activityLog) Add(e ActivityEntry) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seq++
	if e.Time == "" {
		e.Time = time.Now().UTC().Format(time.RFC3339)
	}
	a.entries = append([]ActivityEntry{e}, a.entries...)
	if len(a.entries) > 50 {
		a.entries = a.entries[:50]
	}
}

func (a *activityLog) IncDot() {
	a.mu.Lock()
	a.counters.DotQueries++
	a.mu.Unlock()
}

func (a *activityLog) IncSni() {
	a.mu.Lock()
	a.counters.SniConns++
	a.mu.Unlock()
}

func (a *activityLog) IncRejected() {
	a.mu.Lock()
	a.counters.Rejected++
	a.mu.Unlock()
}

func (a *activityLog) IncForwarded() {
	a.mu.Lock()
	a.counters.Forwarded++
	a.mu.Unlock()
}

func (a *activityLog) Snapshot() ([]ActivityEntry, ActivityCounters) {
	a.mu.Lock()
	defer a.mu.Unlock()
	entries := append([]ActivityEntry(nil), a.entries...)
	if len(entries) > 20 {
		entries = entries[:20]
	}
	return entries, a.counters
}
