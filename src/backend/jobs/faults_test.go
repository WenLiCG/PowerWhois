package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/redis/go-redis/v9"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"typonamer/config"
	"typonamer/internal/testutil"
	"typonamer/lookup/lookupinfo"
)

func TestFailedPublicationNeverQueuesAnIncompleteTask(t *testing.T) {
	r := testutil.Redis(t)
	s := New(r, "publication:")
	ctx := context.Background()
	r.Set(ctx, s.Prefix+"tasks", "wrong-type", 0)
	task, _, err := s.Create(ctx, Request{Domains: []string{"example.com"}}, "same")
	if err == nil {
		t.Fatal("invalid index accepted")
	}
	if r.Exists(ctx, s.key(task.ID, "meta"), s.Prefix+"idem:same", s.key(task.ID, "input")).Val() != 0 || r.ZCard(ctx, s.Prefix+"queued").Val() != 0 {
		t.Fatal("failed publication left a visible task")
	}
	r.Del(ctx, s.Prefix+"tasks")
	task, reused, err := s.Create(ctx, Request{Domains: []string{"example.com"}}, "same")
	if err != nil || reused || task.ID == "" {
		t.Fatal(task, reused, err)
	}
}

type lostPublicationReply struct{ once atomic.Bool }

func (h *lostPublicationReply) DialHook(next redis.DialHook) redis.DialHook {
	return func(ctx context.Context, network, addr string) (net.Conn, error) { return next(ctx, network, addr) }
}
func (h *lostPublicationReply) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h *lostPublicationReply) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		e := next(ctx, cmd)
		if e == nil && cmd.Name() == "eval" && cmd.Args()[1] == createScript && h.once.CompareAndSwap(false, true) {
			return errors.New("publication reply lost")
		}
		return e
	}
}
func TestLostPublicationReplyKeepsCommittedInputForIdempotentRetry(t *testing.T) {
	r := testutil.Redis(t)
	r.AddHook(&lostPublicationReply{})
	s := New(r, "lost-reply:")
	ctx := context.Background()
	req := Request{Domains: []string{"example.com", "example.org"}}
	first, _, e := s.Create(ctx, req, "same")
	if e == nil {
		t.Fatal("fault not injected")
	}
	same, reused, e := s.Create(ctx, req, "same")
	if e != nil || !reused || first.ID != same.ID || r.LLen(ctx, s.key(same.ID, "input")).Val() != 2 {
		t.Fatal("lost response destroyed committed input", e)
	}
}

func TestLostLeaseFencesControlsCreationAndFinalState(t *testing.T) {
	r := testutil.Redis(t)
	s := New(r, "fence:")
	ctx := context.Background()
	task, _, e := s.Create(ctx, Request{Domains: []string{"example.com"}}, "")
	if e != nil {
		t.Fatal(e)
	}
	paused, e := s.Control(ctx, task.ID, "pause")
	if e != nil {
		t.Fatal(e)
	}
	stored, e := s.Get(ctx, task.ID)
	if e != nil || paused.UpdatedAt != stored.UpdatedAt || paused.UpdatedAt == task.UpdatedAt {
		t.Fatal("pause did not return its persisted transition timestamp")
	}
	runctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- s.Run(runctx) }()
	select {
	case <-s.Ready:
	case <-time.After(3 * time.Second):
		t.Fatal("startup")
	}
	defer func() { cancel(); <-done }()
	stored, e = s.Get(ctx, task.ID)
	if e != nil || stored.UpdatedAt != paused.UpdatedAt {
		t.Fatal("restart changed an untouched task timestamp")
	}
	r.Set(ctx, s.Prefix+"worker", "new-owner", time.Minute)
	if _, e = s.Control(ctx, task.ID, "resume"); e == nil {
		t.Fatal("stale control accepted")
	}
	if _, _, e = s.Create(ctx, Request{Domains: []string{"example.org"}}, "late"); e == nil {
		t.Fatal("stale creation accepted")
	}
	task.State = "completed"
	if s.save(ctx, task) == nil {
		t.Fatal("stale final state accepted")
	}
	actual, _ := s.Get(ctx, task.ID)
	if actual.State != "paused" {
		t.Fatal("stale writer changed state", actual.State)
	}
}

func TestResultFailureDoesNotLeaveResultWithoutCount(t *testing.T) {
	r := testutil.Redis(t)
	s := New(r, "commit:")
	ctx := context.Background()
	keys := []string{s.Prefix + "worker", s.key("fixture", "results"), s.key("fixture", "counts")}
	r.Set(ctx, keys[2], "wrong-type", 0)
	args := []interface{}{"", 0, `{"domain":"example.com","status":"registered"}`, "registered"}
	if r.Eval(ctx, resultScript, keys, args...).Err() == nil || r.HLen(ctx, keys[1]).Val() != 0 {
		t.Fatal("partial result commit")
	}
	r.Del(ctx, keys[2])
	r.HSet(ctx, keys[2], "registered", "9223372036854775807")
	if r.Eval(ctx, resultScript, keys, args...).Err() == nil || r.HLen(ctx, keys[1]).Val() != 0 {
		t.Fatal("count overflow left a result")
	}
	r.Del(ctx, keys[2])
	if e := r.Eval(ctx, resultScript, keys, args...).Err(); e != nil {
		t.Fatal(e)
	}
	r.Eval(ctx, resultScript, keys, args...)
	if r.HGet(ctx, keys[2], "registered").Val() != "1" {
		t.Fatal("duplicate counted twice")
	}
}

func TestInconsistentTaskKeepsEvidenceAndYieldsQueue(t *testing.T) {
	for _, missing := range []string{"input", "counts"} {
		t.Run(missing, func(t *testing.T) {
			ctx := context.Background()
			r := testutil.Redis(t)
			s := New(r, "restore:")
			s.Query = func(_ context.Context, domain, _ string, _, _ int) lookupinfo.QueryResult {
				return lookupinfo.QueryResult{Domain: domain, Status: "registered"}
			}
			task, _, err := s.Create(ctx, Request{Domains: []string{"first.com", "second.com"}}, "")
			if err != nil {
				t.Fatal(err)
			}
			input, results, counts := s.key(task.ID, "input"), s.key(task.ID, "results"), s.key(task.ID, "counts")
			saved := `{"domain":"first.com","status":"unknown","source":"original"}`
			if err := r.HSet(ctx, results, "0", saved).Err(); err != nil {
				t.Fatal(err)
			}
			if missing == "input" {
				if err := r.HSet(ctx, counts, "unknown", 1).Err(); err != nil {
					t.Fatal(err)
				}
				if first, err := r.LPop(ctx, input).Result(); err != nil || first != "first.com" {
					t.Fatal(first, err)
				}
			}
			stop := start(t, s)
			defer stop()
			failed := waitTask(t, s, task.ID, func(t Task) bool { return t.State == "failed" })
			if failed.Error == "" || r.HLen(ctx, results).Val() != 1 || r.HGet(ctx, results, "0").Val() != saved {
				t.Fatal("worker changed results before detecting inconsistent storage")
			}
			next, _, err := s.Create(ctx, Request{Domains: []string{"next.com"}}, "")
			if err != nil {
				t.Fatal(err)
			}
			waitTask(t, s, next.ID, func(t Task) bool { return t.State == "completed" })
			if missing == "input" {
				err = r.LPush(ctx, input, "first.com").Err()
			} else {
				err = r.HSet(ctx, counts, "unknown", 1).Err()
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Control(ctx, task.ID, "resume"); err != nil {
				t.Fatal(err)
			}
			finished := waitTask(t, s, task.ID, func(t Task) bool { return t.State == "completed" })
			if finished.Completed != 2 || finished.Counts["registered"] != 1 || r.HGet(ctx, results, "0").Val() != saved {
				t.Fatal("resumed task did not retain its original result", finished)
			}
		})
	}
}

func TestResultPaginationBoundsBytesWithoutSkippingInputs(t *testing.T) {
	r := testutil.Redis(t)
	s := New(r, "pages:")
	ctx := context.Background()
	names := []string{}
	for i := 0; i < 17; i++ {
		names = append(names, fmt.Sprintf("large%d.com", i))
	}
	task, _, e := s.Create(ctx, Request{Domains: names}, "")
	if e != nil {
		t.Fatal(e)
	}
	for i, name := range names {
		data, _ := json.Marshal(lookupinfo.QueryResult{Order: i, Domain: name, Status: "error", NameServer: []string{strings.Repeat("x", 600000)}, RawResponse: strings.Repeat("x", 2*1024*1024)})
		r.HSet(ctx, s.key(task.ID, "results"), i, data)
	}
	// The 17 records total over 40 MiB. The server will drop a client that
	// buffers them in one reply, even if the HTTP page itself is later trimmed.
	if e := r.ConfigSet(ctx, "client-output-buffer-limit", "normal 16mb 0 0").Err(); e != nil {
		t.Fatal(e)
	}
	if e := r.Do(ctx, "ACL", "SETUSER", "default", "-evalsha", "-hstrlen").Err(); e != nil {
		t.Fatal(e)
	}
	seen := map[int]bool{}
	pages := 0
	for offset := 0; offset >= 0; {
		p, e := s.Results(ctx, task.ID, offset, 1000)
		if e != nil {
			t.Fatal(e)
		}
		data, _ := json.Marshal(p)
		if len(data) > 8*1024*1024 {
			t.Fatal("page too large", len(data))
		}
		for _, item := range p.Items {
			if seen[item.Order] {
				t.Fatal("duplicate page item")
			}
			seen[item.Order] = true
		}
		offset = p.NextOffset
		pages++
	}
	if len(seen) != 17 || pages < 2 {
		t.Fatal("byte pagination skipped results")
	}
	summary, e := s.Results(ctx, task.ID, 0, 1000, false)
	if e != nil || len(summary.Items) == 0 || summary.Items[0].RawResponse != "" || !summary.Items[0].RawResponseAvailable {
		t.Fatal("summary lost evidence reference", e)
	}
	task, e = s.Control(ctx, task.ID, "pause")
	if e != nil {
		t.Fatal(e)
	}
	// This task predates a lower concurrency cap in the current configuration.
	cap := config.GetConfig().BulkCheckConcurrencyLimit
	task.Concurrency = cap + 1
	if err := s.save(ctx, task); err != nil {
		t.Fatal(err)
	}
	retry, e := s.RetryFailed(ctx, task.ID)
	if e != nil || retry.Total != 17 || retry.ParentTaskID != task.ID || retry.Concurrency != cap {
		t.Fatal("retry lost results or exceeded the current cap", retry.Total, retry.Concurrency, e)
	}
	// Legacy evidence can exceed the raw limit while its summary remains readable.
	huge, _ := json.Marshal(lookupinfo.QueryResult{Domain: names[1], Order: 1, RawResponse: strings.Repeat("x", 16*1024*1024)})
	if e := r.HSet(ctx, s.key(task.ID, "results"), 1, huge).Err(); e != nil {
		t.Fatal(e)
	}
	first, e := s.Results(ctx, task.ID, 0, 3)
	if e != nil || len(first.Items) != 1 || first.NextOffset != 1 {
		t.Fatal("oversized legacy result hid the preceding row", e)
	}
	if _, e := s.Results(ctx, task.ID, 1, 1); !errors.Is(e, ErrResultTooLarge) {
		t.Fatal("expected a size error for full legacy evidence", e)
	}
	if e := r.ConfigSet(ctx, "client-output-buffer-limit", "normal 0 0 0").Err(); e != nil {
		t.Fatal(e)
	}
	tiny, e := s.Results(ctx, task.ID, 1, 2, false)
	if e != nil || len(tiny.Items) != 2 || !tiny.Items[0].RawResponseAvailable || tiny.NextOffset != 3 {
		t.Fatal("oversized raw evidence blocked its summary or the following row", e)
	}
	if e := r.HSet(ctx, s.key(task.ID, "results"), 1, "").Err(); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Results(ctx, task.ID, 1, 1, false); e == nil {
		t.Fatal("empty stored result silently treated as an unfinished input")
	}
}

type controlFault struct {
	lostPublicationReply
	before, readback  bool
	armed, unreadable atomic.Bool
}

func (h *controlFault) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if cmd.Name() == "get" && h.unreadable.CompareAndSwap(true, false) {
			return errors.New("readback unavailable")
		}
		if cmd.Name() == "eval" && cmd.Args()[1] == saveScript && h.armed.CompareAndSwap(true, false) {
			if !h.before {
				if err := next(ctx, cmd); err != nil {
					return err
				}
			}
			h.unreadable.Store(h.readback)
			return errors.New("control failed")
		}
		return next(ctx, cmd)
	}
}

func TestControlLostReplyStopsMatchingWorker(t *testing.T) {
	for _, test := range []struct {
		action, target   string
		before, readback bool
	}{
		{"pause", "paused", false, false}, {"cancel", "canceled", false, false},
		{"pause", "paused", false, true}, {"pause", "running", true, false},
	} {
		t.Run(test.action+"-"+test.target, func(t *testing.T) {
			r := testutil.Redis(t)
			h := &controlFault{before: test.before, readback: test.readback}
			r.AddHook(h)
			s := New(r, "control:")
			var calls atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			s.Query = func(ctx context.Context, d, m string, timeout, retries int) lookupinfo.QueryResult {
				if calls.Add(1) == 1 {
					close(entered)
					<-release
				}
				return lookupinfo.QueryResult{Domain: d, Status: "unknown"}
			}
			ctx := context.Background()
			task, _, err := s.Create(ctx, Request{Domains: []string{"a.com", "b.com", "c.com"}, Concurrency: 1}, "")
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- s.runTask(ctx, task.ID) }()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("worker never started")
			}
			h.armed.Store(true)
			got, err := s.Control(ctx, task.ID, test.action)
			if test.readback && !errors.Is(err, ErrControlUnconfirmed) || test.before && err == nil || !test.before && !test.readback && err != nil {
				t.Error("control outcome", got, err)
			}
			if !test.before {
				got, err = s.Control(ctx, task.ID, test.action)
				if err != nil || got.State != test.target {
					t.Error("idempotent control", got, err)
				}
			}
			close(release)
			if err = <-done; err != nil {
				t.Fatal(err)
			}
			got, err = s.Get(ctx, task.ID)
			if test.before {
				if err != nil || got.State != "completed" || got.Completed != 3 {
					t.Fatal("failed write stopped worker", got, err)
				}
				return
			}
			if err != nil || got.State != test.target || calls.Load() != 1 || got.Completed != 0 {
				t.Fatal("late dispatch or commit", got, calls.Load(), err)
			}
			_, err = s.Control(ctx, task.ID, "resume")
			if test.action == "cancel" {
				if !errors.Is(err, ErrConflict) {
					t.Fatal("resumed canceled task")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if err = s.runTask(ctx, task.ID); err != nil || calls.Load() != 4 {
					t.Fatal("resume", err, calls.Load())
				}
			}
		})
	}
}

func TestMissingHistoryAndRunningTaskIsolation(t *testing.T) {
	ctx := context.Background()
	r := testutil.Redis(t)
	s := New(r, "history:")
	task, _, err := s.Create(ctx, Request{Domains: []string{"example.com"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		id := fmt.Sprint(i)
		r.LPush(ctx, s.Prefix+"tasks", id)
	}
	if err = r.Do(ctx, "ZADD", s.Prefix+"queued", "0", "89").Err(); err != nil {
		t.Fatal(err)
	}
	page, err := s.ListPage(ctx, 0, 100)
	if err != nil || len(page.Items) != 0 || len(page.Warnings) != 100 || page.NextOffset != 100 {
		t.Fatal(page, err)
	}
	page, err = s.ListPage(ctx, page.NextOffset, 100)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != task.ID || page.NextOffset != -1 {
		t.Fatal(page, err)
	}
	s.Query = func(ctx context.Context, d, m string, timeout, retries int) lookupinfo.QueryResult {
		if d == "example.com" {
			r.Del(ctx, s.key(task.ID, "meta"))
		}
		return lookupinfo.QueryResult{Domain: d, Status: "unknown"}
	}
	stop := start(t, s)
	defer stop()
	<-s.Ready
	next, _, err := s.Create(ctx, Request{Domains: []string{"next.com"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	waitTask(t, s, next.ID, func(x Task) bool { return x.State == "completed" })
	if n := r.Exists(ctx, s.key(task.ID, "meta"), s.key(task.ID, "results")).Val(); n != 0 {
		t.Fatal("recreated missing metadata or committed a result")
	}
	if r.LLen(ctx, s.Prefix+"tasks").Val() != 102 || r.LLen(ctx, s.key(task.ID, "input")).Val() != 1 {
		t.Fatal("missing evidence removed")
	}
	if _, err = s.Get(ctx, task.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err = r.HSet(ctx, s.key("89", "meta"), "wrong", "type").Err(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ListPage(ctx, 0, 100); err == nil {
		t.Fatal("wrong type silently skipped")
	}
}

func TestRecoveredTaskUsesCurrentConcurrency(t *testing.T) {
	ctx := context.Background()
	s := New(testutil.Redis(t), "cap:")
	cap := config.GetConfig().BulkCheckConcurrencyLimit
	names := make([]string, cap+1)
	for i := range names {
		names[i] = fmt.Sprintf("host%d.com", i)
	}
	task, _, err := s.Create(ctx, Request{Domains: names}, "")
	if err != nil {
		t.Fatal(err)
	}
	task.Concurrency = cap + 1
	task.State = "paused"
	if err = s.save(ctx, task); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Control(ctx, task.ID, "resume"); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	entered := make(chan struct{}, cap+1)
	s.Query = func(ctx context.Context, d, m string, timeout, retries int) lookupinfo.QueryResult {
		entered <- struct{}{}
		<-release
		return lookupinfo.QueryResult{Domain: d, Status: "unknown"}
	}
	done := make(chan error, 1)
	go func() { done <- s.runTask(ctx, task.ID) }()
	for range cap {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("not enough workers")
		}
	}
	select {
	case <-entered:
		t.Error("exceeded server cap")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	stored, err := s.Get(ctx, task.ID)
	if err != nil || stored.Concurrency != cap+1 || stored.EffectiveConcurrency != cap || stored.Completed != cap+1 {
		t.Fatal(stored, err)
	}
}

func TestEvidenceAndRetryReplay(t *testing.T) {
	ctx := context.Background()
	r := testutil.Redis(t)
	s := New(r, "evidence:")
	states := []string{"registered", "not_found", "unknown", "error", "timeout"}
	names := []string{"one.com", "two.com", "three.com", "four.com", "five.com"}
	s.Query = func(ctx context.Context, d, m string, timeout, retries int) lookupinfo.QueryResult {
		return lookupinfo.QueryResult{Domain: d, Status: states[slices.Index(names, d)], RawResponse: strings.Repeat("a", 3014)}
	}
	baseline, err := Normalize(Request{Domains: []string{"EXAMPLE.COM"}, Evidence: "all"})
	raw, _ := json.Marshal(baseline)
	if err != nil || string(raw) != `{"domains":["example.com"],"mode":"whoisQuery","concurrency":15,"timeout":30,"retries":0}` {
		t.Fatal("legacy fingerprint changed", err, string(raw))
	}
	for _, policy := range []string{"all", "exceptions", "none"} {
		request := Request{Domains: names, Evidence: policy}
		parent, _, err := s.Create(ctx, request, policy)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.runTask(ctx, parent.ID); err != nil {
			t.Fatal(err)
		}
		if policy == "all" {
			request.Evidence = ""
		}
		if same, reused, err := s.Create(ctx, request, policy); err != nil || !reused || same.ID != parent.ID {
			t.Fatal("old creation key not replayed", err)
		}
		if _, _, err = s.Create(ctx, Request{Domains: names, Evidence: policy, Name: "different"}, policy); !errors.Is(err, ErrConflict) {
			t.Fatal("name not fingerprinted", err)
		}
		if policy != "all" {
			if _, _, err = s.Create(ctx, Request{Domains: names}, policy); !errors.Is(err, ErrConflict) {
				t.Fatal("policy not fingerprinted", err)
			}
		}
		page, err := s.Results(ctx, parent.ID, 0, 1000)
		if err != nil || len(page.Items) != len(names) {
			t.Fatal(err, len(page.Items))
		}
		for i, row := range page.Items {
			omitted := policy == "none" || policy == "exceptions" && i == 0
			if row.RawResponseOmitted != omitted || (row.RawResponse == "") != omitted || row.Status != states[i] || row.Order != i {
				t.Fatalf("policy %s index %d", policy, i)
			}
		}
		usage, err := r.MemoryUsage(ctx, s.key(parent.ID, "results")).Result()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("policy %s: %d bytes, 5 records containing 3014 bytes before retention", policy, usage)
		key := "retry-" + policy
		responses := make(chan Task, 5)
		for range cap(responses) {
			go func() {
				child, e := s.RetryFailed(ctx, parent.ID, key)
				if e != nil {
					t.Error(e)
				}
				responses <- child
			}()
		}
		child := <-responses
		if child.Total != 3 || child.Evidence != policy || child.ParentTaskID != parent.ID {
			t.Fatal("bad retry", child)
		}
		for i := 1; i < cap(responses); i++ {
			if (<-responses).ID != child.ID {
				t.Fatal("duplicate child")
			}
		}
		parent.State = "queued"
		if err = s.save(ctx, parent); err != nil {
			t.Fatal(err)
		}
		replay, e := s.RetryFailed(ctx, parent.ID, key)
		if e != nil || replay.ID != child.ID {
			t.Fatal("replay rechecked parent state", e)
		}
	}
	checkBackup(t, s)
}
