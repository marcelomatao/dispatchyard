package main

import (
	"context"
	"errors"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// A run whose last broker did not start again still stops the rest.
func TestNoBrokerHasNothingToStop(t *testing.T) {
	b, err := startBroker(t.Context(), t.TempDir(), "none", "false", nil)
	if b != nil || err == nil {
		t.Fatalf("a program that ends at once is broker %v, %v", b, err)
	}
	if err := b.stop(); err != nil {
		t.Error(err)
	}
}

func TestTallyKeepsPercentilesWithinFivePercent(t *testing.T) {
	var y tally
	for i := 1; i <= 10000; i++ {
		y.add(float64(i)/10, 0)
	}
	for share, want := range map[float64]float64{0.5: 500, 0.99: 990, 1: 1000} {
		if got := y.at(share); got < want || got > want*bucketStep {
			t.Errorf("%v of the calls took under %.1f ms, want %.1f and at most 5%% more", share, got, want)
		}
	}
	if new(tally).at(0.99) != 0 {
		t.Error("no calls took some time")
	}
	y.add(math.MaxFloat64, 0) // past the last bucket
	if y.at(1) <= 1000 {
		t.Error("a call past the last bucket was lost")
	}
}

func TestGrowthIsTheSlopeOfTheSecondHalf(t *testing.T) {
	var all []sample
	for i := range 100 {
		mb := 50.0
		if i < 50 {
			mb = float64(i) // it fills up first, which is no growth
		}
		all = append(all, sample{at: time.Duration(i) * time.Minute, mb: mb})
	}
	if g := growth(all); math.Abs(g) > 1e-9 {
		t.Errorf("a broker that filled up and stayed grew by %v MB an hour", g)
	}
	for i := range all {
		all[i].mb = float64(i) / 10
	}
	if g := growth(all); math.Abs(g-6) > 1e-9 {
		t.Errorf("0.1 MB a minute is %v MB an hour, want 6", g)
	}
	if growth(all[:2]) != 0 {
		t.Error("two samples say something")
	}
}

func TestJudgeNamesWhatMissesATarget(t *testing.T) {
	targets := Targets{Limits: map[string]float64{"release": 10, "register": 10}, ErrorsPerMillion: 500000, MemoryMB: 100, GrowthMBPerHour: 1, GrowthAfter: "1h"}
	at := func(ran time.Duration, ms, mb float64, errs int) *Report {
		b := newBook()
		for _, op := range []string{"release", "register"} {
			tl := &tally{Calls: 1}
			tl.add(ms, 0)
			b.ops[op] = tl
		}
		for range errs {
			b.took("release", time.Now(), errors.New("no"))
		}
		for i := range 10 {
			b.memory("broker-1", sample{at: ran * time.Duration(i) / 10, mb: mb * float64(i+1) / 10})
		}
		r := &Report{ran: ran}
		r.fill(b)
		r.judge(targets)
		return r
	}
	for name, c := range map[string]struct {
		r    *Report
		want []string
	}{
		"kept":                     {at(10*time.Hour, 5, 5, 0), nil},
		"too short to judge":       {at(time.Minute, 5, 50, 0), nil},
		"slow":                     {at(time.Minute, 11, 5, 0), []string{"register: 99 of 100", "release: 99 of 100"}},
		"too many errors":          {at(time.Minute, 5, 5, 3), []string{"3 of 5 calls failed"}},
		"grows":                    {at(2*time.Hour, 5, 50, 0), []string{"broker-1 grew by"}},
		"too large":                {at(time.Minute, 5, 101, 0), []string{"broker-1 held 101 MB"}},
		"an operation never tried": {&Report{Ops: map[string]opReport{"release": {Calls: 1, P99: 1}}}, []string{"register was never done"}},
	} {
		if name == "an operation never tried" {
			c.r.judge(targets)
		}
		if len(c.r.Failures) != len(c.want) || !slices.EqualFunc(c.r.Failures, c.want, strings.HasPrefix) {
			t.Errorf("%s: %q, want %q", name, c.r.Failures, c.want)
		}
	}
}

// What was slowest, and when, is told beside the disk's own slowest write.
func TestAMissNamesTheDisksOwnTime(t *testing.T) {
	b := newBook()
	b.ops["release"] = &tally{Calls: 2}
	b.ops["release"].add(6400, 3*time.Minute)
	b.ops["release"].add(5, 4*time.Minute)
	b.disk.add(6300, 3*time.Minute)
	r := &Report{}
	r.fill(b)
	r.judge(Targets{Limits: map[string]float64{"release": 10}, MemoryMB: 1, GrowthAfter: "1h"})
	if len(r.Failures) != 1 || !strings.HasSuffix(r.Failures[0], "the slowest 6400.0 ms at 3m0s, and the disk's own slowest write 6300.0 ms at 3m0s") {
		t.Errorf("failures: %q", r.Failures)
	}
}

func TestTheDiskIsTimed(t *testing.T) {
	b, dir := newBook(), t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 3*diskEvery)
	defer cancel()
	timeDisk(ctx, dir, b, func(line string) { t.Error(line) })
	if left, err := os.ReadDir(dir); b.disk.Calls == 0 || b.disk.maxMS <= 0 || err != nil || len(left) != 0 {
		t.Errorf("%d writes, the slowest %v ms, left %v, %v", b.disk.Calls, b.disk.maxMS, left, err)
	}
	said := ""
	timeDisk(ctx, dir+"/gone", b, func(line string) { said = line })
	if !strings.HasPrefix(said, "load: the disk is not timed") {
		t.Errorf("a folder that is not there: %q", said)
	}
}

func TestTheTargetsFileReads(t *testing.T) {
	d, err := readTargets("targets.json")
	if err != nil {
		t.Fatal(err)
	}
	if d.agents() != 120 || d.between() != time.Minute || d.duration() != 24*time.Hour || d.growthAfter() >= d.duration() {
		t.Errorf("%d agents, a lease each %s, for %s", d.agents(), d.between(), d.duration())
	}
	for _, op := range []string{"register", "heartbeat", "request_lease", "release", "raise_blocker", "answer_blocker", "answer_arrives", "restart"} {
		if d.Limits[op] <= 0 {
			t.Errorf("%s has no limit", op)
		}
	}
	d.Machines = 0
	if d.check() == nil {
		t.Error("targets with no machine")
	}
}
