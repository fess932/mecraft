package main

import (
	"fmt"
	"log"
	"slices"
	"sync"
	"time"
)

// crafter places crafting orders; *Hub in the app, a fake in tests.
type crafter interface {
	Craft(it Item, amount int64, auto bool) (*Job, error)
}

// Maintainer keeps every enabled rule at its level: it feeds Decide with
// facts from the store and carries out what it says. It holds no policy.
type Maintainer struct {
	store    *Store
	hub      crafter
	rules    *Rules
	interval time.Duration
	journal  journal
}

func NewMaintainer(store *Store, hub crafter, rules *Rules, interval time.Duration) *Maintainer {
	return &Maintainer{store: store, hub: hub, rules: rules, interval: interval}
}

// Run checks the levels every interval and right after any job changes
// state. OC sends stock changes before the job state, so the stock is
// already up to date when a finished order is seen.
func (m *Maintainer) Run() {
	t := time.NewTicker(m.interval)
	defer t.Stop()
	for {
		select {
		case <-t.C:
		case <-m.store.JobEvents():
		}
		m.Tick(time.Now())
	}
}

// Tick decides on every rule once and places the orders that are due.
// It must not run concurrently with itself.
func (m *Maintainer) Tick(now time.Time) {
	if st := m.store.Status(); st.Connected && !st.LastSync.IsZero() {
		m.rules.Relabel(m.store)
	}
	for _, key := range m.rules.keys() {
		m.step(key, now)
	}
}

func (m *Maintainer) step(key string, now time.Time) {
	var r Rule
	var f Facts
	var d Decision
	m.rules.update(key, func(rule Rule, s *ruleState) {
		r = rule
		f = m.store.Facts(r, s.JobID, now)
		d = Decide(r, s.Memory, f)
		s.Memory, s.Why, s.Note = d.Memory, d.Why, d.Note
	})
	if d.Why == WhyOrder {
		// Sending may block, so not under the lock of the rules.
		job, err := m.hub.Craft(r.Item(), d.Amount, true)
		m.rules.update(key, func(_ Rule, s *ruleState) {
			if err != nil {
				s.Memory = s.Memory.retry(now, WhySendError, "не отправлен: "+err.Error())
				s.Why, s.Note = WhySendError, s.Outcome
			} else {
				s.Memory = s.Memory.placed(now, job.ID, f.Stock)
				s.Note = fmt.Sprintf("заказ #%d: отправлен", job.ID)
			}
			d.Why, d.Note = s.Why, s.Note
		})
		if err == nil {
			log.Printf("maintain: %s × %d (job #%d)", r.Label, d.Amount, job.ID)
		}
	}
	if d.Why != "" { // the rule was not deleted meanwhile
		m.record(r, d, now)
	}
}

// record keeps changes of the reason in the journal and logs the ones that
// explain why nothing is ordered. The normal course of an order is left out,
// and a reason that comes back after each try is logged once.
func (m *Maintainer) record(r Rule, d Decision, now time.Time) {
	m.journal.add(Entry{Time: now, Key: r.Key, Label: r.Label, Why: d.Why, Note: d.Note})
	switch d.Why {
	case WhyOrder, WhyInFlight, WhyArrival, WhyEnough, WhyOff:
		return
	}
	m.rules.update(r.Key, func(_ Rule, s *ruleState) {
		if s.logged != d.Why {
			s.logged = d.Why
			log.Printf("maintain: %s: %s (%s)", r.Label, d.Note, d.Why)
		}
	})
}

// Facts collects what a decision on the rule depends on, all at one moment.
func (s *Store) Facts(r Rule, jobID int64, now time.Time) Facts {
	s.mu.RLock()
	defer s.mu.RUnlock()
	f := Facts{
		Now:         now,
		Synced:      s.connected && !s.lastSync.IsZero(),
		ConnectedAt: s.connectedAt,
		CPUsAt:      s.cpusAt,
	}
	if it, ok := s.findItem(r.Watched()); ok {
		f.Have = it.Size
	}
	if it, ok := s.findItem(r.Key); ok {
		f.Stock, f.Craftable = it.Size, it.Craftable
	}
	f.CPU, f.CPUs = s.craftingIn(r.Key)
	for _, j := range s.jobs {
		switch {
		case j.ID == jobID:
			cp := *j
			f.Job = &cp
		case j.Open() && j.Key() == r.Key:
			cp := *j
			f.Other = &cp
		}
	}
	return f
}

// Entry is one change of mind about a rule.
type Entry struct {
	Time  time.Time `json:"time"`
	Key   string    `json:"key"`
	Label string    `json:"label"`
	Why   Why       `json:"why"`
	Note  string    `json:"note"`
}

const journalSize = 1000

// journal remembers the latest decisions, one entry per change.
type journal struct {
	mu   sync.Mutex
	list []Entry
	last map[string]Entry
}

func (j *journal) add(e Entry) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if p, ok := j.last[e.Key]; ok && p.Why == e.Why && p.Note == e.Note {
		return
	}
	if j.last == nil {
		j.last = map[string]Entry{}
	}
	j.last[e.Key] = e
	if len(j.list) >= journalSize {
		j.list = slices.Delete(j.list, 0, len(j.list)-journalSize+1)
	}
	j.list = append(j.list, e)
}

// RuleDebug is all there is to know about a rule right now: enough to turn
// a wrong decision into a test of Decide.
type RuleDebug struct {
	Rule    Rule    `json:"rule"`
	Why     Why     `json:"why"`
	Note    string  `json:"note"`
	Memory  Memory  `json:"memory"`
	Facts   Facts   `json:"facts"`
	Journal []Entry `json:"journal"` // oldest first
}

// Debug describes every rule whose label or key contains the text.
func (m *Maintainer) Debug(text string, now time.Time) []RuleDebug {
	out := []RuleDebug{}
	for _, key := range m.rules.keys() {
		m.rules.update(key, func(r Rule, s *ruleState) {
			if matches(text, r.Label, r.Key) {
				out = append(out, RuleDebug{Rule: r, Why: s.Why, Note: s.Note, Memory: s.Memory, Facts: m.store.Facts(r, s.JobID, now)})
			}
		})
	}
	m.journal.mu.Lock()
	defer m.journal.mu.Unlock()
	for i := range out {
		for _, e := range m.journal.list {
			if e.Key == out[i].Rule.Key {
				out[i].Journal = append(out[i].Journal, e)
			}
		}
	}
	return out
}
