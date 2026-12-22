package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

type played struct {
	Seconds int64     `json:"seconds"`
	Last    time.Time `json:"last"`
}

// session is the game being played now. It is saved as it goes, so that the
// time is not lost when Torch is closed before the game.
type session struct {
	ID      string    `json:"id"`
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
	Seconds int64     `json:"seconds"` // counted so far
	Seen    time.Time `json:"seen"`    // when it was last counted
}

type playtime struct {
	Versions map[string]played `json:"versions"`
	Session  *session          `json:"session,omitempty"`
}

const (
	countEvery = 10 * time.Second
	saveEvery  = time.Minute
)

// count adds the time since the last look. A long gap means the computer was
// asleep, and sleep is not play.
func (s *session) count(now time.Time) {
	now = now.Round(0) // by the clock on the wall, which also runs during sleep
	gap := now.Sub(s.Seen)
	if gap < 0 || gap > 3*countEvery {
		gap = countEvery
	}
	if whole := int64(gap / time.Second); whole > 0 {
		s.Seconds += whole
		s.Seen = now
	}
}

func (p *playtime) finish() {
	if s := p.Session; s != nil {
		if p.Versions == nil {
			p.Versions = map[string]played{}
		}
		p.Versions[s.ID] = played{Seconds: p.Versions[s.ID].Seconds + s.Seconds, Last: s.Seen}
		p.Session = nil
	}
}

func (a *app) playtimePath() string { return filepath.Join(a.conf, "playtime.json") }

// savePlaytime is called with the lock held.
func (a *app) savePlaytime() {
	if b, err := json.Marshal(a.playtime); err == nil {
		writeAtomic(a.playtimePath(), b)
	}
}

// startSession is called with the lock held.
func (a *app) startSession(id string, pid int) {
	now := time.Now().Round(0)
	a.playtime.finish()
	a.playtime.Session = &session{ID: id, PID: pid, Started: now, Seen: now}
	a.savePlaytime()
}

// countSession keeps counting until the game is over. By then another one may
// have been started, which must not be ended with it.
func (a *app) countSession(s *session, over <-chan struct{}) {
	tick := time.NewTicker(countEvery)
	defer tick.Stop()
	saved := time.Now()
	for {
		ended := false
		select {
		case <-over:
			ended = true
		case <-tick.C:
		}
		a.mu.Lock()
		s.count(time.Now())
		if ended && a.playtime.Session == s {
			a.playtime.finish()
		}
		if ended || time.Since(saved) >= saveEvery {
			a.savePlaytime()
			saved = time.Now()
		}
		a.mu.Unlock()
		if ended {
			return
		}
	}
}

// loadPlaytime also picks up a game that was started before Torch was closed:
// one still open is watched again, one that has ended is added up.
func (a *app) loadPlaytime() {
	if b, err := os.ReadFile(a.playtimePath()); err == nil {
		if json.Unmarshal(b, &a.playtime) != nil {
			os.Rename(a.playtimePath(), a.playtimePath()+".damaged")
			a.playtime = playtime{}
		}
	}
	s := a.playtime.Session
	if s == nil {
		return
	}
	if alive(s.PID, s.Started) {
		if p, err := os.FindProcess(s.PID); err == nil {
			now := time.Now().Round(0)
			s.Seconds += max(0, int64(now.Sub(s.Seen)/time.Second))
			s.Seen = now
			a.running, a.proc = s.ID, p
			go a.watchFound(s)
			return
		}
	}
	// The game writes to its log up to the very end.
	if st, err := os.Stat(filepath.Join(a.store.gameDir(s.ID), outputLog)); err == nil && st.ModTime().After(s.Seen) {
		s.Seconds += int64(st.ModTime().Sub(s.Seen) / time.Second)
		s.Seen = st.ModTime()
	}
	a.playtime.finish()
	a.savePlaytime()
}

func (a *app) watchFound(s *session) {
	over := make(chan struct{})
	go a.countSession(s, over)
	for alive(s.PID, s.Started) {
		time.Sleep(2 * time.Second)
	}
	close(over)
	a.mu.Lock()
	a.running, a.proc = "", nil
	a.mu.Unlock()
}

// playedNow is called with the lock held. It includes the game going on.
func (a *app) playedNow() map[string]played {
	out := map[string]played{}
	for id, p := range a.playtime.Versions {
		out[id] = p
	}
	if s := a.playtime.Session; s != nil {
		out[s.ID] = played{Seconds: out[s.ID].Seconds + s.Seconds, Last: s.Seen}
	}
	return out
}
