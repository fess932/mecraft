package main

import (
	"fmt"
	"time"
)

// Automatic ordering is split in two. Decide is the whole policy: a pure
// function from a rule, its memory and the facts about the network to a
// decision. Maintainer (maintain.go) gathers the facts, carries the decision
// out and records it. A wrong order is therefore always reproducible: take
// the facts from /debug/rules and put them into a test of Decide.
//
// What keeps orders from doubling is that ME, not our memory, is the source
// of truth: an order goes out only when no unfinished order of the item is
// known and a recent enough CPU report shows nobody crafting it.

// Why is the reason behind a decision, stable for logs and tests.
type Why string

const (
	WhyOff       Why = "off"         // the rule is disabled
	WhyNoOC      Why = "no_oc"       // OC is not connected or not synced
	WhyNoReport  Why = "no_report"   // too early after connecting to trust the CPU report
	WhyInFlight  Why = "in_flight"   // our order is on its way
	WhyRetry     Why = "retry"       // the last order failed, waiting to try again
	WhyArrival   Why = "arrival"     // the order is done, its items are not counted yet
	WhyEnough    Why = "enough"      // nothing to do
	WhyNoPattern Why = "no_pattern"  // ME cannot craft the item
	WhyOtherJob  Why = "other_job"   // another unfinished order of the same item
	WhyInCPU     Why = "in_cpu"      // ME crafts the item already
	WhyOrder     Why = "order"       // order now
	WhySendError Why = "send_failed" // the order did not reach OC
)

const (
	// Retry delays after a failed order: 5s, doubling up to a minute.
	retryMin = 5 * time.Second
	retryMax = time.Minute
	// arrivalWait is how long a finished order may wait for its items to
	// show up in the stock before the next one is placed anyway.
	arrivalWait = time.Second
	// connectQuiet is how old a connection must be when the CPU report is
	// made. An order sent just before a break may still be calculated by ME,
	// and until that ends no CPU shows it.
	connectQuiet = 10 * time.Second
)

// Memory is what a rule remembers between decisions. It only paces orders;
// losing it (a restart) must never lead to a second order.
type Memory struct {
	JobID   int64     `json:"job,omitempty"`     // our order in flight
	Base    int64     `json:"base,omitempty"`    // stock when it was placed
	Ordered time.Time `json:"ordered,omitzero"`  // when it was placed
	Settled time.Time `json:"settled,omitzero"`  // when the last order ended
	NextTry time.Time `json:"nextTry,omitzero"`  // no orders before this
	Fails   int       `json:"fails,omitempty"`   // failures in a row
	Waiting Why       `json:"waiting,omitempty"` // why NextTry is set
	Outcome string    `json:"outcome,omitempty"` // how the last order ended, for the UI
}

// Facts is everything a decision depends on besides the rule and its memory.
type Facts struct {
	Now         time.Time `json:"now"`
	Synced      bool      `json:"synced"` // OC is connected and sent the full stock
	ConnectedAt time.Time `json:"connectedAt,omitzero"`
	Have        int64     `json:"have"`            // stock of the watched item
	Stock       int64     `json:"stock"`           // stock of the item itself
	Craftable   bool      `json:"craftable"`       // ME has a pattern for the item
	Job         *Job      `json:"job,omitempty"`   // the order in Memory, nil if unknown
	Other       *Job      `json:"other,omitempty"` // another unfinished order of the item
	CPUsAt      time.Time `json:"cpusAt,omitzero"` // time of the CPU report
	CPUs        int       `json:"cpus"`            // CPUs crafting the item in that report
	CPU         string    `json:"cpu,omitempty"`   // name of the first of them
}

// Decision is what to do about a rule now. Amount is set only for WhyOrder.
type Decision struct {
	Why    Why
	Note   string
	Amount int64
	Memory Memory
}

// Decide is pure and idempotent: the same input gives the same decision, and
// deciding again from the returned memory changes nothing.
func Decide(r Rule, mem Memory, f Facts) Decision {
	say := func(why Why, format string, args ...any) Decision {
		return Decision{Why: why, Note: fmt.Sprintf(format, args...), Memory: mem}
	}
	if !r.Enabled {
		return say(WhyOff, "выключено")
	}
	if !f.Synced {
		return say(WhyNoOC, "ждёт подключения OC")
	}
	if f.CPUsAt.Before(f.ConnectedAt.Add(connectQuiet)) {
		return say(WhyNoReport, "смотрит, что уже крафтится в ME")
	}

	if mem.JobID != 0 {
		if f.Job != nil && f.Job.Open() {
			return say(WhyInFlight, "заказ #%d: %s", f.Job.ID, stateText(f.Job.State))
		}
		mem = settle(mem, f)
	}
	if f.Now.Before(mem.NextTry) {
		return say(mem.Waiting, "%s", mem.Outcome)
	}

	if !r.Due(f.Have, f.Stock) {
		switch {
		case r.Capped(f.Stock):
			return say(WhyEnough, "предмета уже не меньше лимита")
		case r.Drain():
			return say(WhyEnough, "ресурс переработан до порога")
		}
		return say(WhyEnough, "в норме")
	}
	if !f.Craftable {
		return say(WhyNoPattern, "нет шаблона крафта в ME")
	}
	if f.Other != nil {
		return say(WhyOtherJob, "ждёт заказ #%d: %s", f.Other.ID, stateText(f.Other.State))
	}
	// A CPU report older than the end of our last order may still show that
	// order, so one CPU there does not count, but a second one is somebody
	// else's.
	if f.CPUs > 1 || f.CPUs == 1 && !f.CPUsAt.Before(mem.Settled) {
		return say(WhyInCPU, "уже крафтится в ME (%s), ждёт", f.CPU)
	}

	d := say(WhyOrder, "заказывает")
	if d.Amount = r.Batch; d.Amount <= 0 {
		d.Amount = r.Target - f.Have
	}
	return d
}

// settle closes the order in memory, which is no longer in flight.
func settle(mem Memory, f Facts) Memory {
	id := mem.JobID
	mem.JobID = 0
	if f.Job == nil || f.Job.State == "lost" {
		// The connection broke. ME may well be crafting it still: Settled
		// stays, so that any CPU with the item counts.
		mem.Outcome = fmt.Sprintf("заказ #%d потерян", id)
		return mem
	}
	mem.Settled = f.Now
	if f.Job.State == "done" {
		mem.Fails, mem.NextTry = 0, time.Time{}
		mem.Outcome = fmt.Sprintf("заказ #%d готов", id)
		// OC sends stock changes first, but a busy computer can lag; do not
		// order again before the crafted items count.
		if f.Stock <= mem.Base {
			mem.NextTry, mem.Waiting = f.Now.Add(arrivalWait), WhyArrival
		}
		return mem
	}
	reason := stateText(f.Job.State)
	if f.Job.Reason != "" {
		reason += ": " + f.Job.Reason
	}
	return mem.retry(f.Now, WhyRetry, fmt.Sprintf("заказ #%d — %s", id, reason))
}

// placed remembers an order that was sent.
func (mem Memory) placed(now time.Time, job, stock int64) Memory {
	mem.JobID, mem.Base, mem.Ordered = job, stock, now
	return mem
}

// retry counts a failure and puts the next order off.
func (mem Memory) retry(now time.Time, why Why, what string) Memory {
	mem.Fails++
	d := retryDelay(mem.Fails)
	mem.NextTry, mem.Waiting = now.Add(d), why
	mem.Outcome = fmt.Sprintf("%s; повтор через %s", what, waitText(d))
	return mem
}

// retryDelay is the wait after the given number of failures in a row.
func retryDelay(fails int) time.Duration {
	d := retryMin
	for i := 1; i < fails && d < retryMax; i++ {
		d *= 2
	}
	return min(d, retryMax)
}

// waitText shows a retry delay as "20 с" or "1 мин".
func waitText(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d мин", d/time.Minute)
	}
	return fmt.Sprintf("%d с", d/time.Second)
}
