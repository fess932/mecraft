package main

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"testing"
	"time"
)

// simME imitates the game: an ME network with an OC computer that talks to
// a real Store and Maintainer. Links break, the server and the OC script
// restart, orders fail, the player crafts by hand, all at random.
type simME struct {
	t      *testing.T
	rnd    *rand.Rand
	path   string
	now    time.Time
	start  time.Time
	crafts []*simCraft
	stock  int64

	// the server; replaced by a restart
	hub   *Hub
	store *Store
	m     *Maintainer

	linked  bool
	report  time.Time // next CPU report
	tracked map[string]*simCraft
	orders  int
	log     []string
}

type simCraft struct {
	manual bool
	state  string    // what OC says: computing, running, done, failed
	sent   string    // the last state told to the server
	run    time.Time // when it leaves the calculation for a CPU
	end    time.Time
	amount int64
}

var simItem = Item{Name: "fluoroantimonic acid", Label: "Кислота", Craftable: true, Fluid: true}

func (s *simME) logf(format string, args ...any) {
	s.log = append(s.log, s.now.Sub(s.start).String()+" "+fmt.Sprintf(format, args...))
}

func (s *simME) startServer() {
	s.store = NewStore()
	s.store.now = func() time.Time { return s.now }
	s.hub = NewHub(s.store, "")
	s.hub.run = fmt.Sprintf("run%d", len(s.log))
	cfg, err := LoadConfig(s.path)
	if err != nil {
		s.t.Fatal(err)
	}
	s.m = NewMaintainer(s.store, s, NewRules(s.path, cfg), 5*time.Second)
}

func (s *simME) chance(p float64) bool { return s.rnd.Float64() < p }

func (s *simME) secs(from, to int) time.Duration {
	return time.Duration(from+s.rnd.Intn(to-from+1)) * time.Second
}

// Craft is the server ordering. This is where a double order shows.
func (s *simME) Craft(it Item, amount int64, auto bool) (*Job, error) {
	for _, c := range s.crafts {
		// Nobody can know of a craft by hand before the next CPU report.
		if c.manual && s.now.Sub(c.run) <= 6*time.Second {
			continue
		}
		for _, l := range s.log[max(0, len(s.log)-25):] {
			s.t.Log(l)
		}
		s.t.Fatalf("%s: a second order next to %+v", s.now.Sub(s.start), *c)
	}
	s.orders++
	job := s.store.NewJob(it, amount, auto)
	c := &simCraft{state: "computing", amount: amount, run: s.now.Add(s.secs(0, 8))}
	c.end = c.run.Add(s.secs(1, 90))
	s.crafts = append(s.crafts, c)
	s.tracked[s.hub.wireJob(job.ID)] = c
	s.logf("ordered #%d", job.ID)
	return job, nil
}

func (s *simME) sync() {
	s.store.SetFluids([]Fluid{{Name: simItem.Name, Label: simItem.Label, Amount: s.stock, Craftable: true}})
}

func (s *simME) cpus() {
	msg := inMsg{Type: "cpus", CPUs: []wireCPU{{}}}
	for _, c := range s.crafts {
		if c.state == "running" {
			msg.CPUs = append(msg.CPUs, wireCPU{Busy: true, Parts: []wireItem{{Name: simItem.Name, Label: simItem.Label}}})
		}
	}
	s.hub.dispatch(msg)
	s.report = s.now.Add(5 * time.Second)
}

func (s *simME) unlink() {
	if s.linked {
		s.linked = false
		s.store.SetConnected(false, "")
		s.store.FailOpenJobs("OC отключился")
	}
}

func (s *simME) second() {
	s.now = s.now.Add(time.Second)

	// ME works on whether anybody listens or not
	left := s.crafts[:0]
	for _, c := range s.crafts {
		switch {
		case c.state == "computing" && !s.now.Before(c.run):
			if c.state = "running"; !c.manual && s.chance(0.2) {
				c.state = "failed"
			}
		case c.state == "running" && !s.now.Before(c.end):
			c.state = "done"
			s.stock += c.amount
		}
		if c.state == "computing" || c.state == "running" {
			left = append(left, c)
		}
	}
	s.crafts = left
	if s.stock > 0 && s.chance(0.3) {
		s.stock -= min(s.stock, int64(s.rnd.Intn(30)))
	}

	switch {
	case s.chance(0.01):
		s.logf("link lost")
		s.unlink()
	case s.chance(0.004):
		s.logf("server restarted")
		s.linked = false
		s.startServer()
	case s.chance(0.004):
		s.logf("OC restarted")
		s.unlink()
		s.tracked = map[string]*simCraft{}
	case s.chance(0.004):
		s.logf("craft by hand")
		s.crafts = append(s.crafts, &simCraft{manual: true, state: "running", run: s.now, end: s.now.Add(s.secs(1, 200)), amount: 10})
	}

	if !s.linked && s.chance(0.2) {
		s.logf("connected")
		s.linked = true
		s.store.SetConnected(true, "sim")
		s.store.BeginItems()
		s.store.EndItems()
		s.sync()
		s.cpus()
	}
	if s.linked {
		s.sync()
		for id, c := range s.tracked {
			if c.state != c.sent {
				c.sent = c.state
				s.hub.dispatch(inMsg{Type: "job", Job: id, State: c.state})
			}
			if c.state == "done" || c.state == "failed" {
				delete(s.tracked, id)
			}
		}
		if !s.now.Before(s.report) {
			s.cpus()
		}
	}
	s.m.Tick(s.now)
}

// Whatever breaks and restarts, an item is never ordered while ME still
// crafts it, and the ordering never gets stuck.
func TestNeverOrdersTwice(t *testing.T) {
	for seed := range int64(40) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			s := &simME{
				t: t, rnd: rand.New(rand.NewSource(seed)), now: t0, start: t0,
				path: filepath.Join(t.TempDir(), "mecraft.json"), tracked: map[string]*simCraft{},
			}
			rules := NewRules(s.path, defaultConfig())
			if err := rules.Put(Rule{Key: simItem.Key(), Name: simItem.Name, Label: simItem.Label, Target: 1 << 40, Batch: 50, Enabled: true, Fluid: true}); err != nil {
				t.Fatal(err)
			}
			s.startServer()
			for range 6 * 3600 {
				s.second()
			}
			if s.orders < 100 {
				t.Fatalf("only %d orders in six hours: the ordering got stuck", s.orders)
			}
		})
	}
}

// A report about a job of the previous server run must not touch the job
// that has the same number now.
func TestJobsOfAnotherRunAreIgnored(t *testing.T) {
	store := NewStore()
	old, hub := NewHub(store, ""), NewHub(store, "")
	old.run, hub.run = "old", "new"
	j := store.NewJob(simItem, 1, true)
	for _, id := range []any{old.wireJob(j.ID), float64(j.ID), nil} {
		hub.dispatch(inMsg{Type: "job", Job: id, State: "done"})
	}
	if got, _ := store.Job(j.ID); got.State != "sent" {
		t.Fatalf("state %q after foreign reports, want sent", got.State)
	}
	hub.dispatch(inMsg{Type: "job", Job: hub.wireJob(j.ID), State: "running"})
	if got, _ := store.Job(j.ID); got.State != "running" {
		t.Fatalf("state %q, want running", got.State)
	}
}

func TestLongOrderIsNotForgotten(t *testing.T) {
	store := NewStore()
	long := store.NewJob(simItem, 1, true)
	for range maxJobs * 2 {
		j := store.NewJob(Item{Name: "a:b", Label: "B"}, 1, true)
		store.UpdateJob(j.ID, "failed", "")
	}
	if j, ok := store.Job(long.ID); !ok || !j.Open() {
		t.Fatal("a running order was pushed out by finished ones")
	}
	if n := len(store.Jobs()); n > maxJobs {
		t.Fatalf("%d jobs kept, want at most %d", n, maxJobs)
	}
}

func TestDebugExplainsRules(t *testing.T) {
	store := NewStore()
	connect(store)
	store.BeginItems()
	store.EndItems()
	store.SetFluids([]Fluid{{Name: simItem.Name, Label: simItem.Label, Amount: 1, Craftable: true}})
	rules := NewRules(filepath.Join(t.TempDir(), "mecraft.json"), defaultConfig())
	if err := rules.Put(Rule{Key: simItem.Key(), Name: simItem.Name, Label: simItem.Label, Target: 10, Enabled: true, Fluid: true}); err != nil {
		t.Fatal(err)
	}
	m := NewMaintainer(store, &fakeCrafter{store: store}, rules, time.Second)
	now := time.Now()
	for range 3 { // repeated ticks add nothing
		m.Tick(now)
	}
	got := m.Debug("кисл", now)
	if len(got) != 1 || got[0].Why != WhyInFlight || got[0].Facts.Job == nil || len(got[0].Journal) != 2 {
		t.Fatalf("got %+v", got)
	}
	if n := len(m.Debug("нет такого", now)); n != 0 {
		t.Fatalf("%d rules match a foreign text", n)
	}
}
