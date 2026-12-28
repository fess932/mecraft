package main

import (
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Rule orders crafts of an item automatically.
//
// In the level mode (Mode "") it keeps the item stocked: when the network
// holds less than Target, Batch items are ordered (or the shortfall when
// Batch is 0). In the drain mode it processes a resource the recipe uses:
// Batch items are ordered while the network holds more than Target of
// Source and, when Cap is set, less than Cap of the item itself.
type Rule struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Damage      int    `json:"damage"`
	Label       string `json:"label"`
	Target      int64  `json:"target"`
	Batch       int64  `json:"batch"`
	Enabled     bool   `json:"enabled"`
	Fluid       bool   `json:"fluid,omitempty"`
	Mode        string `json:"mode,omitempty"`
	Source      string `json:"source,omitempty"` // key of the resource in the drain mode
	SourceLabel string `json:"sourceLabel,omitempty"`
	Cap         int64  `json:"cap,omitempty"` // drain mode: stop at this much of the item; 0 means no limit
}

// ModeDrain processes Source down to Target.
const ModeDrain = "drain"

func (r Rule) Drain() bool { return r.Mode == ModeDrain }

// Watched is the key whose stock the rule compares with Target.
func (r Rule) Watched() string {
	if r.Drain() {
		return r.Source
	}
	return r.Key
}

// Due tells whether another order is needed, given the stock of the
// watched item (have) and of the item itself (stock).
func (r Rule) Due(have, stock int64) bool {
	if r.Drain() {
		return have > r.Target && !r.Capped(stock)
	}
	return have < r.Target
}

// Capped tells whether a drain rule reached its limit of the item.
func (r Rule) Capped(stock int64) bool {
	return r.Drain() && r.Cap > 0 && stock >= r.Cap
}

// SourceUnit is "л" for a fluid resource and "шт." otherwise.
func (r Rule) SourceUnit() string {
	if strings.HasPrefix(r.Source, fluidKeyPrefix) {
		return "л"
	}
	return "шт."
}

func (r Rule) Item() Item {
	return Item{Name: r.Name, Damage: r.Damage, Label: r.Label, Craftable: true, Fluid: r.Fluid}
}

// ruleState is runtime only: what the last decision was and what the next
// one has to remember.
type ruleState struct {
	Memory
	Why    Why
	Note   string
	logged Why // last reason written to the log
}

// RuleView is a rule with its live state, for the UI.
type RuleView struct {
	Rule
	Have      int64 // stock of the watched item: the item itself or the resource
	InNet     bool  // the watched item is in the network
	Stock     int64 // stock of the item itself
	Craftable bool
	Note      string
	JobID     int64
	Ordered   time.Time
}

// Busy tells whether the rule wants another order right now.
func (v RuleView) Busy() bool { return v.Enabled && v.Due(v.Have, v.Stock) }

// Rules holds the stock levels and writes them back into the config file
// together with the other settings.
type Rules struct {
	mu    sync.Mutex
	path  string
	cfg   Config // settings other than Rules, kept to rewrite the file
	rules map[string]*Rule
	state map[string]*ruleState
}

func NewRules(path string, cfg Config) *Rules {
	rs := &Rules{path: path, cfg: cfg, rules: map[string]*Rule{}, state: map[string]*ruleState{}}
	for _, r := range cfg.Rules {
		r := r
		rs.rules[r.Key] = &r
	}
	rs.cfg.Rules = nil
	return rs
}

// save writes the config with the current rules. Caller holds mu.
func (rs *Rules) save() error {
	list := make([]Rule, 0, len(rs.rules))
	for _, r := range rs.rules {
		list = append(list, *r)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Label != list[j].Label {
			return list[i].Label < list[j].Label
		}
		return list[i].Key < list[j].Key
	})
	cfg := rs.cfg
	cfg.Rules = list
	return writeConfig(rs.path, cfg)
}

func (rs *Rules) Get(key string) (Rule, bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r, ok := rs.rules[key]
	if !ok {
		return Rule{}, false
	}
	return *r, true
}

// keys lists the rules in a fixed order.
func (rs *Rules) keys() []string {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return slices.Sorted(maps.Keys(rs.rules))
}

// update runs fn on a rule and its state under the lock. It does nothing if
// the rule is gone.
func (rs *Rules) update(key string, fn func(Rule, *ruleState)) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r, ok := rs.rules[key]
	if !ok {
		return
	}
	s := rs.state[key]
	if s == nil {
		s = &ruleState{}
		rs.state[key] = s
	}
	fn(*r, s)
}

// Levels returns the live state of every rule by key.
func (rs *Rules) Levels(store *Store) map[string]*RuleView {
	views := rs.Views(store)
	out := make(map[string]*RuleView, len(views))
	for i := range views {
		out[views[i].Key] = &views[i]
	}
	return out
}

func (rs *Rules) Put(r Rule) error {
	switch r.Mode {
	case "":
		if r.Target <= 0 {
			return errors.New("уровень должен быть больше нуля")
		}
		if r.Batch < 0 {
			return errors.New("партия не может быть отрицательной")
		}
		r.Source, r.SourceLabel, r.Cap = "", "", 0
	case ModeDrain:
		if r.Source == "" {
			return errors.New("выбери ресурс, который перерабатывать")
		}
		if r.Source == r.Key {
			return errors.New("ресурс должен отличаться от того, что крафтится")
		}
		if r.Target < 0 {
			return errors.New("порог не может быть отрицательным")
		}
		if r.Cap < 0 {
			return errors.New("лимит предмета не может быть отрицательным")
		}
		if r.Batch <= 0 {
			return errors.New("укажи, сколько заказывать за раз")
		}
	default:
		return fmt.Errorf("неизвестный режим %q", r.Mode)
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	old, existed := rs.rules[r.Key]
	rs.rules[r.Key] = &r
	if err := rs.save(); err != nil {
		if existed {
			rs.rules[r.Key] = old
		} else {
			delete(rs.rules, r.Key)
		}
		return err
	}
	// A changed rule gets a fresh chance right away.
	if st := rs.state[r.Key]; st != nil {
		st.NextTry = time.Time{}
		st.Fails = 0
	}
	return nil
}

func (rs *Rules) Delete(key string) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	old, ok := rs.rules[key]
	if !ok {
		return nil
	}
	delete(rs.rules, key)
	if err := rs.save(); err != nil {
		rs.rules[key] = old
		return err
	}
	delete(rs.state, key)
	return nil
}

func (rs *Rules) SetEnabled(key string, on bool) error {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r, ok := rs.rules[key]
	if !ok {
		return errors.New("правило не найдено")
	}
	prev := r.Enabled
	r.Enabled = on
	if err := rs.save(); err != nil {
		r.Enabled = prev
		return err
	}
	if st := rs.state[key]; st != nil {
		st.NextTry = time.Time{}
		st.Fails = 0
	}
	return nil
}

// Views returns rules sorted by label with live stock and state.
func (rs *Rules) Views(store *Store) []RuleView {
	rs.mu.Lock()
	out := make([]RuleView, 0, len(rs.rules))
	for k, r := range rs.rules {
		v := RuleView{Rule: *r}
		if st := rs.state[k]; st != nil {
			v.Note, v.JobID, v.Ordered = st.Note, st.JobID, st.Ordered
		}
		out = append(out, v)
	}
	rs.mu.Unlock()
	for i := range out {
		if it, ok := store.FindItem(out[i].Key); ok {
			out[i].Stock, out[i].Craftable = it.Size, it.Craftable
		}
		if it, ok := store.FindItem(out[i].Watched()); ok {
			out[i].Have, out[i].InNet = it.Size, true
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Label != out[j].Label {
			return out[i].Label < out[j].Label
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// Relabel moves rules to the new names of their items. A key holds the
// label, which changes with the game's language and translation; the rule
// would then watch an item that is no longer there. The new name is taken
// only when the old key is gone and exactly one craftable item has the same
// id: with several NBT variants there is no telling which one was meant.
// A rule already set for the new name wins, the old one stays as it is.
// Resources of drain rules are not craftable as a rule and are left alone.
func (rs *Rules) Relabel(store *Store) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	var stale []string
	for key, r := range rs.rules {
		if _, ok := store.FindItem(key); !ok && !r.Fluid {
			stale = append(stale, key)
		}
	}
	changed := false
	for _, key := range stale {
		r := rs.rules[key]
		it, ok := store.onlyCraftable(r.Name, r.Damage)
		if !ok {
			continue
		}
		if _, taken := rs.rules[it.Key()]; taken {
			continue
		}
		log.Printf("rules: %q is now %q", r.Label, it.Label)
		moved := *r
		moved.Key, moved.Label = it.Key(), it.Label
		delete(rs.rules, key)
		delete(rs.state, key)
		rs.rules[moved.Key] = &moved
		changed = true
	}
	if changed {
		if err := rs.save(); err != nil {
			log.Printf("rules: save: %v", err)
		}
	}
}
