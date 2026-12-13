package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"typonamer/config"
	"typonamer/log"
	"typonamer/lookup/lookuper"
	"typonamer/lookup/lookupinfo"
	"typonamer/utils"
)

var ErrNotFound = errors.New("task not found")
var ErrConflict = errors.New("task state or idempotency key conflict")
var ErrNoRetryResults = errors.New("no failed or unknown results to retry")
var ErrResultTooLarge = errors.New("stored result exceeds safe response size; use summary results")
var ErrInvalidRequest = errors.New("invalid task request")

var ErrInconsistent = errors.New("task data inconsistent; check Redis and a matching backup")
var ErrControlUnconfirmed = errors.New("task state unconfirmed; refresh the task before continuing")

type Request struct {
	parentID    string
	Domains     []string `json:"domains"`
	Mode        string   `json:"mode"`
	Concurrency int      `json:"concurrency"`
	Timeout     int      `json:"timeout"`
	Retries     int      `json:"retries"`
	Name        string   `json:"name,omitempty"`
	Evidence    string   `json:"evidence,omitempty"`
}
type Task struct {
	Name                 string         `json:"name,omitempty"`
	Evidence             string         `json:"evidence"`
	EffectiveConcurrency int            `json:"effectiveConcurrency,omitempty"`
	ParentTaskID         string         `json:"parentTaskId,omitempty"`
	ID                   string         `json:"id"`
	State                string         `json:"state"`
	Mode                 string         `json:"mode"`
	Total                int            `json:"total"`
	Completed            int            `json:"completed"`
	Counts               map[string]int `json:"counts"`
	Concurrency          int            `json:"concurrency"`
	Timeout              int            `json:"timeout"`
	Retries              int            `json:"retries"`
	CreatedAt            string         `json:"createdAt"`
	UpdatedAt            string         `json:"updatedAt"`
	Error                string         `json:"error,omitempty"`
}

func (t *Task) setState(state string) {
	t.State = state
	t.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
}

type Page struct {
	Statuses     []string                 `json:"statuses,omitempty"`
	MatchedTotal *int                     `json:"matchedTotal,omitempty"`
	Items        []lookupinfo.QueryResult `json:"items"`
	Offset       int                      `json:"offset"`
	NextOffset   int                      `json:"nextOffset"`
	Total        int                      `json:"total"`
}
type QueryFunc func(context.Context, string, string, int, int) lookupinfo.QueryResult

type Store struct {
	Ready    chan struct{}
	Redis    *redis.Client
	Prefix   string
	Query    QueryFunc
	mu       sync.Mutex
	cancel   context.CancelFunc
	activeID string
	owner    string
	ctx      context.Context
}

func New(r *redis.Client, prefix string) *Store {
	return &Store{Redis: r, Prefix: prefix, Query: lookuper.Query, Ready: make(chan struct{})}
}
func (s *Store) key(id, part string) string { return s.Prefix + "task:" + id + ":" + part }

func Normalize(r Request) (Request, error) {
	if len(r.Domains) == 0 || len(r.Domains) > 1000000 {
		return r, fmt.Errorf("domains must contain 1..1000000 names")
	}
	r.Name = strings.TrimSpace(r.Name)
	if utf8.RuneCountInString(r.Name) > 80 {
		return r, errors.New("task name exceeds 80 characters")
	}
	switch r.Evidence {
	case "", "all":
		r.Evidence = "" // Preserve the exact JSON hashed by pre-policy clients.
	case "exceptions", "none":
	default:
		return r, errors.New("evidence must be all, exceptions, or none")
	}
	if r.Mode == "" {
		r.Mode = "whoisQuery"
	}
	switch r.Mode {
	case "dns":
		r.Mode = "dnsQuery"
	case "whois":
		r.Mode = "whoisQuery"
	case "mixed":
		r.Mode = "mixedQuery"
	case "proxy":
		r.Mode = "whoisQueryWithProxy"
	}
	if !lookuper.ValidMode(r.Mode) {
		return r, fmt.Errorf("unknown query mode")
	}
	if r.Concurrency == 0 {
		r.Concurrency = min(15, config.GetConfig().BulkCheckConcurrencyLimit)
	}
	if r.Timeout == 0 {
		r.Timeout = 30
	}
	if r.Concurrency < 1 || r.Concurrency > min(256, config.GetConfig().BulkCheckConcurrencyLimit) || r.Timeout < 1 || r.Timeout > 120 || r.Retries < 0 || r.Retries > 5 {
		return r, fmt.Errorf("invalid concurrency (server cap), timeout (1..120), or retries (0..5)")
	}
	seen := make(map[string]bool, len(r.Domains))
	domains := make([]string, 0, len(r.Domains))
	for i, d := range r.Domains {
		n, err := utils.TrimAndGetMainDomain(d)
		if err != nil {
			// Clients drop blank lines before submitting, so name the value as well as its position.
			if preview := []rune(d); len(preview) > 80 {
				d = string(preview[:80]) + "…"
			}
			return r, fmt.Errorf("invalid domain at line %d: %q", i+1, d)
		}
		if !seen[n] {
			seen[n] = true
			domains = append(domains, n)
		}
	}
	r.Domains = domains
	return r, nil
}

// A retry key identifies the operation and parent, never a mutable snapshot of its failures.
func retryFingerprint(parent string) string {
	sum := sha256.Sum256([]byte("retry:" + parent))
	return hex.EncodeToString(sum[:])
}

func (s *Store) replay(ctx context.Context, key, fingerprint string) (Task, bool, error) {
	if key == "" {
		return Task{}, false, nil
	}
	if len(key) > 128 {
		return Task{}, false, fmt.Errorf("%w: idempotency key exceeds 128 bytes", ErrInvalidRequest)
	}
	old, err := s.Redis.Get(ctx, s.Prefix+"idem:"+key).Result()
	if err == redis.Nil {
		return Task{}, false, nil
	}
	if err != nil {
		return Task{}, false, err
	}
	sum, id, ok := strings.Cut(old, ":")
	if !ok || sum != fingerprint {
		return Task{}, false, ErrConflict
	}
	t, err := s.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		err = ErrInconsistent
	}
	return t, true, err
}

func (s *Store) Create(ctx context.Context, r Request, idempotency string) (Task, bool, error) {
	r, err := Normalize(r)
	if err != nil {
		return Task{}, false, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
	}
	fingerprint := ""
	if idempotency != "" {
		if r.parentID != "" {
			fingerprint = retryFingerprint(r.parentID)
		} else {
			raw, _ := json.Marshal(r)
			sum := sha256.Sum256(raw)
			fingerprint = hex.EncodeToString(sum[:])
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, reused, err := s.replay(ctx, idempotency, fingerprint); reused || err != nil {
		return t, reused, err
	}
	idemKey := s.Prefix + "idem:" + idempotency
	now := time.Now().UTC().Format(time.RFC3339Nano)
	t := Task{Name: r.Name, Evidence: r.Evidence, ID: uuid.NewString(), ParentTaskID: r.parentID, State: "queued", Mode: r.Mode, Total: len(r.Domains), Concurrency: r.Concurrency, Timeout: r.Timeout, Retries: r.Retries, CreatedAt: now, UpdatedAt: now, Counts: map[string]int{}}
	if t.Evidence == "" {
		t.Evidence = "all"
	}
	data, _ := json.Marshal(t)
	inputKey := s.key(t.ID, "input")
	published := false
	defer func() {
		if !published {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			// A lost publication response may hide success; never remove a published input.
			s.Redis.Eval(cleanup, `if redis.call('EXISTS',KEYS[1])==0 then return redis.call('DEL',KEYS[2]) end return 0`, []string{s.key(t.ID, "meta"), inputKey})
		}
	}()
	for i := 0; i < len(r.Domains); i += 1000 {
		end := min(i+1000, len(r.Domains))
		args := make([]interface{}, end-i)
		for j, d := range r.Domains[i:end] {
			args[j] = d
		}
		if e := s.Redis.Eval(ctx, `redis.call('RPUSH',KEYS[1],unpack(ARGV)); return redis.call('EXPIRE',KEYS[1],3600)`, []string{inputKey}, args...).Err(); e != nil {
			return Task{}, false, e
		}
	}
	useKey := "0"
	if idempotency != "" {
		useKey = "1"
	}
	err = s.Redis.Eval(ctx, createScript, []string{s.Prefix + "worker", s.key(t.ID, "meta"), inputKey, s.Prefix + "tasks", s.Prefix + "queued", idemKey}, s.owner, t.ID, data, fingerprint+":"+t.ID, len(r.Domains), useKey, time.Now().UnixMilli()).Err()
	published = err == nil
	return t, false, err
}

func decodeTask(id string, data []byte, counts map[string]string) (Task, error) {
	var t Task
	if err := json.Unmarshal(data, &t); err != nil {
		return t, err
	}
	if t.ID != id || t.Total <= 0 || t.Total > 1000000 {
		return t, ErrInconsistent
	}
	if t.Evidence == "" {
		t.Evidence = "all"
	}
	t.Counts = make(map[string]int, len(counts))
	t.Completed = 0
	for k, v := range counts {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 1000000 || !ValidStatus(k) {
			return t, ErrInconsistent
		}
		t.Counts[k] = n
		t.Completed += n
	}
	return t, nil
}

func (s *Store) Get(ctx context.Context, id string) (Task, error) {
	data, err := s.Redis.Get(ctx, s.key(id, "meta")).Bytes()
	if err == redis.Nil {
		return Task{}, ErrNotFound
	}
	if err != nil {
		return Task{}, err
	}
	counts, err := s.Redis.HGetAll(ctx, s.key(id, "counts")).Result()
	if err != nil {
		return Task{}, err
	}
	return decodeTask(id, data, counts)
}

type TaskWarning struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

type TaskPage struct {
	Items      []Task        `json:"items"`
	Offset     int           `json:"offset"`
	NextOffset int           `json:"nextOffset"`
	Warnings   []TaskWarning `json:"warnings,omitempty"`
}

func (s *Store) List(ctx context.Context, offset, limit int) ([]Task, error) {
	p, err := s.ListPage(ctx, offset, limit)
	return p.Items, err
}

func (s *Store) ListPage(ctx context.Context, offset, limit int) (TaskPage, error) {
	p := TaskPage{Items: []Task{}, Offset: offset, NextOffset: -1}
	if offset < 0 || limit < 1 || limit > 1000 || offset+limit < offset {
		return p, ErrInvalidRequest
	}
	ids, err := s.Redis.LRange(ctx, s.Prefix+"tasks", int64(offset), int64(offset+limit)).Result()
	if err != nil || len(ids) == 0 {
		return p, err
	}
	if len(ids) > limit {
		ids = ids[:limit]
		p.NextOffset = offset + limit // consumed history IDs include missing records
	}
	pipe := s.Redis.Pipeline()
	metas := make([]*redis.StringCmd, len(ids))
	counts := make([]*redis.MapStringStringCmd, len(ids))
	for i, id := range ids {
		metas[i] = pipe.Get(ctx, s.key(id, "meta"))
		counts[i] = pipe.HGetAll(ctx, s.key(id, "counts"))
	}
	if _, err := pipe.Exec(ctx); err != nil && !errors.Is(err, redis.Nil) {
		return p, err
	}
	for i, id := range ids {
		rawCounts, err := counts[i].Result()
		if err != nil {
			return p, err
		}
		data, err := metas[i].Bytes()
		if err == redis.Nil {
			p.Warnings = append(p.Warnings, TaskWarning{id, "missing_meta"})
			continue
		}
		if err != nil {
			return p, err
		}
		t, err := decodeTask(id, data, rawCounts)
		if err != nil {
			return p, fmt.Errorf("task %s: %w", id, err)
		}
		p.Items = append(p.Items, t)
	}
	return p, nil
}

// Controls and worker commits serialize on mu; a paused/canceled task cannot receive late results.
func (s *Store) Control(ctx context.Context, id, action string) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, err := s.Get(ctx, id)
	if err != nil {
		return t, err
	}
	stopActive := func() {
		if s.activeID == id && s.cancel != nil {
			s.cancel()
		}
	}
	switch action {
	case "pause":
		if t.State == "paused" {
			stopActive()
			return t, nil
		}
		if t.State != "running" && t.State != "queued" {
			return t, ErrConflict
		}
		t.setState("paused")
	case "resume":
		if t.State == "running" || t.State == "queued" {
			return t, nil
		}
		if t.State != "paused" && t.State != "failed" {
			return t, ErrConflict
		}
		t.setState("queued")
		t.Error = ""
	case "cancel":
		if t.State == "canceled" {
			stopActive()
			return t, nil
		}
		if t.State == "completed" {
			return t, ErrConflict
		}
		t.setState("canceled")
	default:
		return t, fmt.Errorf("unknown task action")
	}
	if err = s.save(ctx, t); err != nil {
		// Lost reply: the write may have taken effect. Do not let an unconfirmed stop keep dispatching.
		check, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		stored, readErr := s.Get(check, id)
		if readErr != nil {
			stopActive()
			return Task{}, ErrControlUnconfirmed
		}
		if stored.State != t.State {
			return stored, err
		}
		t = stored
	}
	stopActive()
	return t, nil
}
func (s *Store) save(ctx context.Context, t Task) error {
	t.Completed = 0
	t.Counts = nil
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	created, _ := time.Parse(time.RFC3339Nano, t.CreatedAt)
	n, err := s.Redis.Eval(ctx, saveScript, []string{s.Prefix + "worker", s.key(t.ID, "meta"), s.Prefix + "queued"}, s.owner, data, t.State, t.ID, created.UnixMilli()).Int()
	if err == nil && n < 0 {
		return ErrNotFound
	}
	return err
}

func (s *Store) RetryFailed(ctx context.Context, id string, keys ...string) (Task, error) {
	var key string
	if len(keys) > 0 {
		key = keys[0]
	}
	if replay, reused, err := s.replay(ctx, key, retryFingerprint(id)); reused || err != nil {
		return replay, err
	}
	t, err := s.Get(ctx, id)
	if err != nil {
		return t, err
	}
	if t.State == "running" || t.State == "queued" {
		return t, ErrConflict
	}
	domains := []string{}
	for offset := 0; offset >= 0; {
		page, e := s.Results(ctx, id, offset, 1000, false)
		if e != nil {
			return t, e
		}
		for _, r := range page.Items {
			if Retryable(r.Status) {
				domains = append(domains, r.Domain)
			}
		}
		offset = page.NextOffset
	}
	if len(domains) == 0 {
		return t, ErrNoRetryResults
	}
	concurrency := min(t.Concurrency, config.GetConfig().BulkCheckConcurrencyLimit)
	task, _, err := s.Create(ctx, Request{parentID: id, Domains: domains, Mode: t.Mode, Concurrency: concurrency, Timeout: t.Timeout, Retries: t.Retries, Evidence: t.Evidence}, key)
	return task, err
}

// Run owns a renewable lease. One backend per namespace keeps scheduling and control simple.
// shortcut: jobs execute in FIFO order, add fair multi-job scheduling only for multi-tenant deployments.
func (s *Store) Run(ctx context.Context) error {
	s.owner = uuid.NewString()
	lease := s.Prefix + "worker"
	ok, err := s.Redis.SetNX(ctx, lease, s.owner, 15*time.Second).Result()
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("another backend owns the task worker lease")
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	s.ctx = ctx
	defer s.Redis.Eval(context.Background(), `if redis.call('GET',KEYS[1])==ARGV[1] then return redis.call('DEL',KEYS[1]) end return 0`, []string{lease}, s.owner)
	leaseErrors := make(chan error, 1)
	go func() {
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				n, e := s.Redis.Eval(ctx, `if redis.call('GET',KEYS[1])==ARGV[1] then return redis.call('PEXPIRE',KEYS[1],15000) end return 0`, []string{lease}, s.owner).Int()
				if e != nil || n != 1 {
					leaseErrors <- fmt.Errorf("worker lease lost")
					stop()
					return
				}
			}
		}
	}()
	if err := s.ImportLegacy(ctx); err != nil {
		return err
	}
	ids, err := s.Redis.LRange(ctx, s.Prefix+"tasks", 0, -1).Result()
	if err != nil {
		return err
	}
	for _, id := range ids {
		t, e := s.Get(ctx, id)
		if e == nil {
			if t.State == "running" {
				t.setState("queued")
			}
			// Reconcile the queue from durable metadata after an interrupted state write.
			e = s.save(ctx, t)
		}
		if e != nil {
			if err := s.isolateMissing(ctx, id, e); err != nil {
				return err
			}
		}
	}
	close(s.Ready)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			select {
			case e := <-leaseErrors:
				return e
			default:
				return nil
			}
		case <-tick.C:
		}
		ids, err = s.Redis.ZRange(ctx, s.Prefix+"queued", 0, 0).Result()
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			if err := s.runTask(ctx, ids[0]); err != nil {
				if e := s.isolateMissing(ctx, ids[0], err); e != nil {
					return e
				}
			}
		}
	}
}

// Keep the history entry and evidence for repair. Never dequeue on a transient read error.
func (s *Store) isolateMissing(ctx context.Context, id string, err error) error {
	if !errors.Is(err, ErrNotFound) {
		return err
	}
	n, e := s.Redis.Eval(ctx, writeGuard+`
if redis.call('EXISTS',KEYS[2])==1 then return 0 end
redis.call('ZREM',KEYS[3],ARGV[2])
return 1`, []string{s.Prefix + "worker", s.key(id, "meta"), s.Prefix + "queued"}, s.owner, id).Int()
	if e == nil && n == 1 {
		log.Warnf("Missing task metadata for %s; skipping until backup is repaired", id)
	}
	return e
}

func (s *Store) runTask(parent context.Context, id string) error {
	s.mu.Lock()
	t, err := s.Get(parent, id)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if t.State != "queued" {
		defer s.mu.Unlock()
		return s.save(parent, t) // reconcile a stale queue entry
	}
	// A partial restore can shift input indices or leave results without their counts.
	pipe := s.Redis.Pipeline()
	inputLength := pipe.LLen(parent, s.key(id, "input"))
	resultCount := pipe.HLen(parent, s.key(id, "results"))
	if _, err = pipe.Exec(parent); err != nil {
		s.mu.Unlock()
		return err
	}
	t.EffectiveConcurrency = min(t.Concurrency, config.GetConfig().BulkCheckConcurrencyLimit, t.Total)
	if t.EffectiveConcurrency < 1 || t.Concurrency > 256 || (t.Evidence != "all" && t.Evidence != "none" && t.Evidence != "exceptions") {
		t.setState("failed")
		t.Error = "invalid stored concurrency or evidence policy; check task configuration"
	} else if inputLength.Val() != int64(t.Total) || resultCount.Val() != int64(t.Completed) || t.Completed > t.Total {
		t.setState("failed")
		t.Error = "cannot verify task inputs and result counts; check Redis and the backup before resuming"
	} else {
		t.setState("running")
	}
	if err = s.save(parent, t); err != nil || t.State == "failed" {
		s.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	s.cancel = cancel
	s.activeID = id
	s.mu.Unlock()
	defer cancel()
	type item struct {
		index  int
		domain string
	}
	ch := make(chan item)
	var wg sync.WaitGroup
	failures := make(chan error, 1)
	fail := func(e error) {
		select {
		case failures <- e:
		default:
		}
		cancel()
	}
	for i := 0; i < t.EffectiveConcurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for v := range ch {
				if ctx.Err() != nil {
					return
				}
				r := s.Query(ctx, v.domain, t.Mode, t.Timeout, t.Retries)
				r.Order = v.index
				if r.RawResponse != "" && (t.Evidence == "none" || t.Evidence == "exceptions" && r.Status == "registered") {
					r.RawResponse = ""
					r.RawResponseAvailable = false
					r.RawResponseOmitted = true
				}
				if ctx.Err() != nil {
					return
				}
				data, e := json.Marshal(r)
				if e != nil {
					fail(e)
					return
				}
				s.mu.Lock()
				if ctx.Err() == nil {
					// Result + count are one atomic commit, fenced by the worker lease. Inputs are never removed.
					_, e = s.Redis.Eval(ctx, resultScript, []string{s.Prefix + "worker", s.key(id, "results"), s.key(id, "counts"), s.key(id, "meta")}, s.owner, v.index, data, r.Status).Result()
				}
				s.mu.Unlock()
				if e != nil {
					fail(e)
					return
				}
			}
		}()
	}
feed:
	for offset := 0; offset < t.Total; offset += 1000 {
		names, e := s.Redis.LRange(ctx, s.key(id, "input"), int64(offset), int64(min(offset+999, t.Total-1))).Result()
		if e != nil {
			if ctx.Err() == nil {
				fail(e)
			}
			break
		}
		fields := make([]string, len(names))
		for i := range names {
			fields[i] = strconv.Itoa(offset + i)
		}
		pipe := s.Redis.Pipeline()
		done := make([]*redis.BoolCmd, len(fields))
		for i, field := range fields {
			done[i] = pipe.HExists(ctx, s.key(id, "results"), field)
		}
		_, e = pipe.Exec(ctx)
		if e != nil {
			if ctx.Err() == nil {
				fail(e)
			}
			break
		}
		for i, d := range names {
			if done[i].Val() {
				continue
			}
			select {
			case <-ctx.Done():
				break feed
			case ch <- item{offset + i, d}:
			}
		}
	}
	close(ch)
	wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancel = nil
	s.activeID = ""
	if parent.Err() != nil {
		return nil
	}
	t, err = s.Get(parent, id)
	if err != nil {
		return err
	}
	if t.State != "running" {
		return nil
	}
	// A control whose state could not be confirmed stopped dispatch. Re-read before rescheduling.
	if ctx.Err() != nil && len(failures) == 0 {
		t.setState("queued")
		return s.save(parent, t)
	}
	select {
	case err = <-failures:
		log.Errorf("Task %s failed during result storage or dispatch (%T): %v", id, err, err)
		t.setState("failed")
		t.Error = "task storage or worker failed; completed results retained"
	default:
		if t.Completed == t.Total {
			t.setState("completed")
		} else {
			t.setState("failed")
			t.Error = "task result count differs from input count; verify the backup before resuming"
		}
	}
	return s.save(parent, t)
}
