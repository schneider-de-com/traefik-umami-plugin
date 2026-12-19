package traefik_umami_plugin

import (
	"fmt"
	"sync"
	"time"
)

// A bounded summary per instance; no identities, paths, or bodies in logs.
type analyticsStats struct {
	mutex  sync.Mutex
	last   time.Time
	counts [6]uint64
}

const (
	eventAccepted = iota
	eventRejected
	eventFailed
	eventDropped
	injectionSkipped
	scriptFailed
)

func (h *PluginHandler) record(kind int) {
	h.stats.mutex.Lock()
	h.stats.counts[kind]++
	now := time.Now()
	if h.stats.last.IsZero() {
		h.stats.last = now
	}
	if now.Sub(h.stats.last) < 5*time.Minute {
		h.stats.mutex.Unlock()
		return
	}
	counts := h.stats.counts
	h.stats.counts = [6]uint64{}
	h.stats.last = now
	h.stats.mutex.Unlock()
	h.log(fmt.Sprintf("analytics summary accepted=%d rejected=%d failed=%d dropped=%d injection_skipped=%d script_failed=%d",
		counts[eventAccepted], counts[eventRejected], counts[eventFailed], counts[eventDropped], counts[injectionSkipped], counts[scriptFailed]))
}
