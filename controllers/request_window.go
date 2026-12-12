package controllers

import (
	"sync"
	"time"
)

// Retain only the current minute of attempts for each account or webhook.
type requestWindow struct {
	mu          sync.Mutex
	attempts    map[string][]time.Time
	nextCleanup time.Time
}

func (w *requestWindow) allow(key string, limit int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-time.Minute)
	if w.attempts == nil {
		w.attempts = make(map[string][]time.Time)
	}
	if !now.Before(w.nextCleanup) {
		for k, times := range w.attempts {
			if times[len(times)-1].Before(cutoff) {
				delete(w.attempts, k)
			}
		}
		w.nextCleanup = now.Add(time.Minute)
	}
	times := w.attempts[key]
	for len(times) > 0 && times[0].Before(cutoff) {
		times = times[1:]
	}
	if len(times) >= limit || (len(times) == 0 && len(w.attempts) >= 65536) {
		return false
	}
	w.attempts[key] = append(times, now)
	return true
}
