package main

import (
	"reflect"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 28, 22, 0, 0, 0, time.UTC)

func TestDecide(t *testing.T) {
	sec := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Second) }
	rule := Rule{Key: "a|0|A", Label: "A", Target: 100, Batch: 30, Enabled: true}
	short := Facts{Now: t0, Synced: true, ConnectedAt: sec(-600), CPUsAt: sec(-3), Have: 10, Stock: 10, Craftable: true}
	job := func(state, reason string) *Job { return &Job{ID: 7, State: state, Reason: reason} }

	tests := []struct {
		name   string
		rule   func(*Rule)
		mem    Memory
		facts  func(*Facts)
		why    Why
		amount int64
		note   string
	}{
		{name: "short of the level", why: WhyOrder, amount: 30},
		{name: "no batch orders the shortfall", rule: func(r *Rule) { r.Batch = 0 }, why: WhyOrder, amount: 90},
		{name: "level reached", facts: func(f *Facts) { f.Have = 100 }, why: WhyEnough, note: "в норме"},
		{name: "disabled", rule: func(r *Rule) { r.Enabled = false }, why: WhyOff},
		{name: "no pattern", facts: func(f *Facts) { f.Craftable = false }, why: WhyNoPattern},
		{name: "OC away", facts: func(f *Facts) { f.Synced = false }, why: WhyNoOC},

		// right after connecting
		{name: "no CPU report yet", facts: func(f *Facts) { f.CPUsAt = time.Time{} }, why: WhyNoReport},
		{name: "CPU report too early", facts: func(f *Facts) { f.ConnectedAt = sec(-12) }, why: WhyNoReport},
		{name: "CPU report late enough", facts: func(f *Facts) { f.ConnectedAt = sec(-13) }, why: WhyOrder, amount: 30},

		// one order at a time
		{name: "our order is sent", mem: Memory{JobID: 7}, facts: func(f *Facts) { f.Job = job("sent", "") }, why: WhyInFlight},
		{name: "our order is calculated", mem: Memory{JobID: 7}, facts: func(f *Facts) { f.Job = job("computing", "") }, why: WhyInFlight},
		{name: "our order runs", mem: Memory{JobID: 7}, facts: func(f *Facts) { f.Job = job("running", "") }, why: WhyInFlight},
		{name: "an order from the web page", facts: func(f *Facts) { f.Other = job("computing", "") }, why: WhyOtherJob},
		{name: "a CPU crafts it", facts: func(f *Facts) { f.CPUs, f.CPU = 1, "Большой" }, why: WhyInCPU, note: "уже крафтится в ME (Большой), ждёт"},
		{name: "our lost order still runs", mem: Memory{JobID: 7}, facts: func(f *Facts) { f.Job, f.CPUs = job("lost", ""), 1 }, why: WhyInCPU},
		{name: "a forgotten order still runs", mem: Memory{JobID: 7}, facts: func(f *Facts) { f.CPUs = 1 }, why: WhyInCPU},
		{name: "our lost order is over", mem: Memory{JobID: 7}, facts: func(f *Facts) { f.Job = job("lost", "") }, why: WhyOrder, amount: 30},

		// after an order
		{name: "done, the next goes at once", mem: Memory{JobID: 7, Base: 5}, facts: func(f *Facts) { f.Job = job("done", "") }, why: WhyOrder, amount: 30},
		{name: "done, the old report still shows it", mem: Memory{JobID: 7, Base: 5}, facts: func(f *Facts) { f.Job, f.CPUs = job("done", ""), 1 }, why: WhyOrder, amount: 30},
		{name: "done, but the old report shows two", mem: Memory{JobID: 7, Base: 5}, facts: func(f *Facts) { f.Job, f.CPUs = job("done", ""), 2 }, why: WhyInCPU},
		{name: "done, a newer report shows one", mem: Memory{Settled: sec(-5)}, facts: func(f *Facts) { f.CPUs = 1 }, why: WhyInCPU},
		{name: "done, items not counted yet", mem: Memory{JobID: 7, Base: 10}, facts: func(f *Facts) { f.Job = job("done", "") }, why: WhyArrival},
		{name: "failed", mem: Memory{JobID: 7}, facts: func(f *Facts) { f.Job = job("failed", "нет ресурсов") }, why: WhyRetry, note: "заказ #7 — ошибка: нет ресурсов; повтор через 5 с"},
		{name: "canceled in the game", mem: Memory{JobID: 7, Fails: 1}, facts: func(f *Facts) { f.Job = job("canceled", "") }, why: WhyRetry, note: "заказ #7 — отменён; повтор через 10 с"},
		{name: "waiting to retry", mem: Memory{NextTry: sec(1), Waiting: WhyRetry, Outcome: "x"}, why: WhyRetry, note: "x"},
		{name: "time to retry", mem: Memory{NextTry: t0, Waiting: WhyRetry}, why: WhyOrder, amount: 30},

		// processing a resource
		{name: "drain above the threshold", rule: func(r *Rule) { r.Mode = ModeDrain }, facts: func(f *Facts) { f.Have = 101 }, why: WhyOrder, amount: 30},
		{name: "drain at the threshold", rule: func(r *Rule) { r.Mode = ModeDrain }, facts: func(f *Facts) { f.Have = 100 }, why: WhyEnough, note: "ресурс переработан до порога"},
		{name: "drain at the cap", rule: func(r *Rule) { r.Mode, r.Cap = ModeDrain, 10 }, facts: func(f *Facts) { f.Have = 101 }, why: WhyEnough, note: "предмета уже не меньше лимита"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, f := rule, short
			if tt.rule != nil {
				tt.rule(&r)
			}
			if tt.facts != nil {
				tt.facts(&f)
			}
			d := Decide(r, tt.mem, f)
			if d.Why != tt.why || d.Amount != tt.amount || tt.note != "" && d.Note != tt.note {
				t.Fatalf("got %s ×%d %q, want %s ×%d %q", d.Why, d.Amount, d.Note, tt.why, tt.amount, tt.note)
			}
			// the same input gives the same decision, and so does its memory
			if again := Decide(r, tt.mem, f); !reflect.DeepEqual(d, again) {
				t.Fatalf("not deterministic: %+v, then %+v", d, again)
			}
			if again := Decide(r, d.Memory, f); !reflect.DeepEqual(d, again) {
				t.Fatalf("not idempotent: %+v, then %+v", d, again)
			}
		})
	}
}
