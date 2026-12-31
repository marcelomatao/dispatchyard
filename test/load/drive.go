package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	dispatchyard "github.com/marcelomatao/dispatchyard/sdk/go"
	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// yard is the running system under test.
type yard struct {
	what string
	// agent is where agent i calls, and the customer it belongs to.
	agent func(i int) (dispatchyard.Endpoint, string)
	key   verify.Key
	// people are the admin API's clients, one for each customer.
	people map[string]adminv1.AdminServiceClient
	// brokers are the processes whose memory is watched, by name.
	brokers map[string]int
	// disk is a folder on the disk that the brokers' machine writes to.
	disk   string
	events func(ctx context.Context) (uint64, error)
	// again starts a broker on the log the run left, and returns where
	// agents call it.
	again func(ctx context.Context) (dispatchyard.Endpoint, error)
	stop  func() error
}

const (
	// leasesPerSession is how many leases an agent takes before its process
	// ends and another begins: agents come and go.
	leasesPerSession = 20
	heartbeatEvery   = 10 * time.Second
	stepTakes        = 500 * time.Millisecond
	sampleEvery      = 10 * time.Second
	diskEvery        = 500 * time.Millisecond
	peopleLookEvery  = time.Second
)

// drive makes the load of t on y until its duration is over or ctx ends.
func drive(ctx context.Context, y *yard, t Targets, say func(string)) *Report {
	began := time.Now()
	run, cancel := context.WithTimeout(ctx, t.duration())
	defer cancel()
	b := newBook()
	var wg sync.WaitGroup
	answered := &answers{at: map[string]time.Time{}}
	for i := range t.agents() {
		wg.Go(func() {
			// Spread over one interval, so that they never act as one.
			if !wait(run, time.Duration(rand.Int64N(int64(min(t.between(), t.duration()/4))+1))) { //nolint:gosec // no secret
				return
			}
			for run.Err() == nil {
				if err := oneSession(run, y, t, b, answered, i); err != nil && run.Err() == nil {
					wait(run, time.Second) // what failed is counted; the next session goes on
				}
			}
		})
	}
	for customer, client := range y.people {
		wg.Go(func() { answerAll(run, client, customer, b, answered) })
	}
	wg.Go(func() { timeDisk(run, y.disk, b, say) })
	watch := func() {
		for name, pid := range y.brokers {
			if mb, err := residentMB(pid); err == nil {
				b.memory(name, sample{at: time.Since(began), mb: mb})
			}
		}
	}
	watch()
	tick, looks := time.NewTicker(min(sampleEvery, t.duration()/10)), 0
	defer tick.Stop()
	for run.Err() == nil {
		select {
		case <-run.Done():
		case <-tick.C:
			watch()
			if looks++; looks%30 == 0 {
				say(fmt.Sprintf("load: %s of %s", time.Since(began).Round(time.Second), t.Duration))
			}
		}
	}
	wg.Wait()
	r := &Report{Began: began.UTC().Format(timeFormat), ran: time.Since(began), Ran: time.Since(began).Round(time.Second).String(),
		What: y.what, Agents: t.agents(), Failures: []string{}}
	if ctx.Err() == nil {
		start := time.Now()
		b.took("restart", start, firstLease(ctx, y))
	}
	r.fill(b)
	if n, err := y.events(context.WithoutCancel(ctx)); err == nil {
		r.Events = n
	}
	return r
}

// firstLease starts a broker on the log as it is by now and takes a lease from
// it: the broker reads all of the log first.
func firstLease(ctx context.Context, y *yard) error {
	at, err := y.again(ctx)
	if err != nil {
		return err
	}
	c, err := dispatchyard.Connect(ctx, dispatchyard.Options{Endpoint: at, TrustedKeys: []verify.Key{y.key}})
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	s, err := c.Register(ctx, dispatchyard.RegisterInput{Label: "after a restart"})
	if err != nil {
		return err
	}
	_, err = c.RequestLease(ctx, dispatchyard.RequestLeaseInput{SessionID: s.ID, Kind: "test", Repo: "repo-0", Command: "make test"})
	return err
}

// wait waits d, and reports false when ctx ended first.
func wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// oneSession is the life of one process of agent i.
func oneSession(ctx context.Context, y *yard, t Targets, b *book, answered *answers, i int) error {
	// count leaves out the calls that the end of the run cut short.
	count := func(op string, start time.Time, err error) error {
		if err == nil || ctx.Err() == nil {
			b.took(op, start, err)
		}
		return err
	}
	at, _ := y.agent(i)
	start := time.Now()
	c, err := dispatchyard.Connect(ctx, dispatchyard.Options{Endpoint: at, TrustedKeys: []verify.Key{y.key}})
	if count("connect", start, err) != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	start = time.Now()
	s, err := c.Register(ctx, dispatchyard.RegisterInput{Label: "load " + strconv.Itoa(i)})
	if count("register", start, err) != nil {
		return err
	}
	beats, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() { stop(); wg.Wait() }()
	wg.Go(func() {
		for wait(beats, min(heartbeatEvery, t.duration()/5)) {
			start := time.Now()
			if _, err := c.Heartbeat(beats, dispatchyard.HeartbeatInput{SessionID: s.ID}); beats.Err() == nil {
				_ = count("heartbeat", start, err)
			}
		}
	})
	for n := range leasesPerSession {
		start = time.Now()
		repo := "repo-" + strconv.Itoa(i%10)
		l, err := c.RequestLease(ctx, dispatchyard.RequestLeaseInput{SessionID: s.ID, Kind: "test", Repo: repo, Command: "make test"})
		if count("request_lease", start, err) != nil {
			return err
		}
		if l.State == "queued" {
			b.queue(withoutNumbers(l.Reason))
		}
		if !wait(ctx, stepTakes) {
			return nil
		}
		start = time.Now()
		if _, err = c.Release(ctx, dispatchyard.ReleaseInput{LeaseID: l.ID}); count("release", start, err) != nil {
			return err
		}
		if rand.Float64() < t.Peak.BlockersPerLease { //nolint:gosec // no secret
			if err := ask(ctx, c, s.ID, repo, n, count, answered); err != nil {
				return err
			}
		}
		// Between half and one and a half intervals: people's work is not
		// a clock's.
		if !wait(ctx, time.Duration(float64(t.between())*(0.5+rand.Float64()))) { //nolint:gosec // no secret
			return nil
		}
	}
	return nil
}

func ask(ctx context.Context, c *dispatchyard.Client, session, repo string, n int, count func(string, time.Time, error) error, answered *answers) error {
	start := time.Now()
	bl, err := c.RaiseBlocker(ctx, dispatchyard.RaiseBlockerInput{SessionID: session, Question: "Merge change " + session + "/" + strconv.Itoa(n) + "?",
		Options: []string{"yes", "no"}, HoldsUp: "the release", Level: dispatchyard.LevelC, Repo: repo, Kind: "merge",
		Evidence: []dispatchyard.EvidenceInput{{SeenAt: time.Now().Add(-time.Second), Text: "The tests pass."}}})
	if count("raise_blocker", start, err) != nil {
		return err
	}
	_, err = c.WaitForAnswer(ctx, bl)
	// How long the answer took to arrive, not how long the person did.
	return count("answer_arrives", answered.when(bl.ID, time.Now()), err)
}

// answers are when each blocker was answered, until its agent has it.
type answers struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (a *answers) set(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.at[id] = time.Now()
}

func (a *answers) when(id string, unknown time.Time) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	at, ok := a.at[id]
	if !ok {
		return unknown
	}
	delete(a.at, id)
	return at
}

// answerAll is a person who answers customer's open blockers as they come.
func answerAll(ctx context.Context, client adminv1.AdminServiceClient, customer string, b *book, answered *answers) {
	count := func(op string, start time.Time, err error) {
		if err == nil || ctx.Err() == nil {
			b.took(op, start, err)
		}
	}
	for wait(ctx, peopleLookEvery) {
		start := time.Now()
		open, err := client.ListBlockers(ctx, &adminv1.ListBlockersRequest{CustomerId: customer, PageSize: 100,
			States: []adminv1.BlockerState{adminv1.BlockerState_BLOCKER_STATE_OPEN}})
		count("list_blockers", start, err)
		for _, bl := range open.GetBlockers() {
			start := time.Now()
			// Before the call: the agent may have the answer before the
			// person has the call's.
			answered.set(bl.GetId())
			_, err := client.AnswerBlocker(ctx, &adminv1.AnswerBlockerRequest{CustomerId: customer, BlockerId: bl.GetId(), Option: "yes"})
			count("answer_blocker", start, err)
		}
	}
}

// withoutNumbers is s with its digits as #, so that one reason is counted once.
func withoutNumbers(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return '#'
		}
		return r
	}, s)
}

// timeDisk times a small write to dir, and its way to the disk, again and
// again until ctx ends.
func timeDisk(ctx context.Context, dir string, b *book, say func(string)) {
	f, err := os.CreateTemp(dir, "disk")
	if err != nil {
		say("load: the disk is not timed: " + err.Error())
		return
	}
	defer func() { _ = errors.Join(f.Close(), os.Remove(f.Name())) }()
	page := make([]byte, 4096)
	for wait(ctx, diskEvery) {
		start := time.Now()
		_, err := f.WriteAt(page, 0)
		if err == nil {
			err = f.Sync()
		}
		if err != nil {
			say("load: the disk is timed no more: " + err.Error())
			return
		}
		b.wrote(start)
	}
}

// residentMB is the memory that process pid holds, in megabytes.
func residentMB(pid int) (float64, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			kb, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v), "kB")), 64)
			return kb / 1024, err
		}
	}
	return 0, errors.New("no VmRSS")
}
