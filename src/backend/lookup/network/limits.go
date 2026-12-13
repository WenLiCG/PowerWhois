package network

import (
	"container/list"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"typonamer/config"
	"typonamer/lookup/lookuperror"
)

var mu sync.Mutex
var active = map[string]slots{}
var next = map[string]time.Time{}
var last = map[string]time.Time{}
var sweepAt time.Time
var waiting = map[string]*list.List{}

type waiter struct {
	public bool
	wake   chan struct{}
}

func init() {
	config.RegisterChangeHook(WakeWaiters)
}

// WakeWaiters notifies blocked Acquire callers (e.g. after concurrency limits change).
func WakeWaiters() {
	mu.Lock()
	defer mu.Unlock()
	for key := range waiting {
		wakeLocked(key)
	}
}

// A full anonymous allocation must not block the oldest eligible administrator.
func wakeLocked(key string) {
	q := waiting[key]
	if q == nil {
		return
	}
	for e := q.Front(); e != nil; e = e.Next() {
		w := e.Value.(waiter)
		if e == q.Front() || !w.public {
			select {
			case w.wake <- struct{}{}:
			default:
			}
			if !w.public {
				return
			}
		}
	}
}

type slots struct {
	total  int
	public int
}

type publicKey struct{}

// WithPublic marks anonymous Web lookups so they leave capacity for authenticated work.
func WithPublic(ctx context.Context) context.Context {
	return context.WithValue(ctx, publicKey{}, true)
}

func IsPublic(ctx context.Context) bool {
	public, _ := ctx.Value(publicKey{}).(bool)
	return public
}

func settings(protocol string) (int, int) {
	c := config.GetConfig()
	if strings.HasPrefix(protocol, "custom:") {
		for _, api := range c.WhoisApis {
			if "custom:"+api.ApiName == protocol {
				return api.ConcurrencyLimit, c.RdapRate
			}
		}
	}
	switch protocol {
	case "dns":
		return c.DnsConcurrency, c.DnsRate
	case "whois":
		return c.WhoisConcurrency, c.WhoisRate
	default:
		return c.RdapConcurrency, c.RdapRate
	}
}

func Acquire(ctx context.Context, protocol string) (func(), error) {
	public := IsPublic(ctx)
	key := "slots:" + protocol
	if err := waitTurn(ctx, key, protocol, true); err != nil {
		return nil, err
	}
	return sync.OnceFunc(func() {
		mu.Lock()
		defer mu.Unlock()
		used := active[protocol]
		used.total--
		if public {
			used.public--
		}
		if used.total == 0 {
			delete(active, protocol)
		} else {
			active[protocol] = used
		}
		wakeLocked(key)
	}), nil
}

// A rate turn is consumed only on departure. Cancellation leaves no reservations.
func Wait(ctx context.Context, protocol, host string) error {
	return waitTurn(ctx, protocol+":"+strings.ToLower(host), protocol, false)
}

func waitTurn(ctx context.Context, key, protocol string, slot bool) error {
	w := waiter{public: slot && IsPublic(ctx), wake: make(chan struct{}, 1)}
	mu.Lock()
	q := waiting[key]
	if q == nil {
		q = list.New()
		waiting[key] = q
	}
	me := q.PushBack(w)
	defer func() {
		q.Remove(me)
		if q.Len() == 0 {
			delete(waiting, key)
		} else {
			wakeLocked(key)
		}
		mu.Unlock()
	}()

	for {
		limit, rate := settings(protocol)
		now := time.Now()
		if ctx.Err() == context.Canceled {
			return context.Canceled
		}
		if deadline, ok := ctx.Deadline(); ok && !now.Before(deadline) || ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("%w: %w", lookuperror.ErrorQueueTimeout, context.DeadlineExceeded)
		}
		var delay time.Duration
		if slot {
			used := active[protocol]
			first := q.Front()
			if used.public >= max(1, limit-max(1, limit/4)) {
				for first != nil && first.Value.(waiter).public {
					first = first.Next()
				}
			}
			if me == first && used.total < limit {
				used.total++
				if w.public {
					used.public++
				}
				active[protocol] = used
				return nil
			}
		} else if me == q.Front() {
			// Recalculate from the last actual grant so changing a rate takes effect in both directions.
			allowed := last[key].Add(time.Second / time.Duration(max(1, rate)))
			if next[key].After(allowed) {
				allowed = next[key]
			}
			delay = allowed.Sub(now)
			if delay <= 0 {
				if !now.Before(sweepAt) {
					for k, sent := range last {
						if now.Sub(sent) >= time.Second {
							delete(last, k)
						}
					}
					for k, until := range next {
						if !until.After(now) {
							delete(next, k)
						}
					}
					sweepAt = now.Add(time.Second)
				}
				last[key] = now
				return nil
			}
		}
		mu.Unlock()
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
			case <-w.wake:
			case <-timer.C:
			}
			timer.Stop()
		} else {
			select {
			case <-ctx.Done():
			case <-w.wake:
			}
		}
		mu.Lock()
	}
}

const maxRetryAfter = 60 * time.Second

func RetryAfter(protocol, host, value string) {
	until, err := http.ParseTime(value)
	if seconds, e := strconv.Atoi(strings.TrimSpace(value)); e == nil && seconds >= 0 {
		until = time.Now().Add(time.Duration(min(seconds, int(maxRetryAfter/time.Second))) * time.Second)
		err = nil
	}
	if err != nil {
		return
	}
	if capUntil := time.Now().Add(maxRetryAfter); until.After(capUntil) {
		until = capUntil
	}
	mu.Lock()
	defer mu.Unlock()
	key := protocol + ":" + strings.ToLower(host)
	if until.After(next[key]) {
		next[key] = until
		wakeLocked(key)
	}
}

type Transport struct {
	Base      http.RoundTripper
	Protocol  string
	remaining *atomic.Int64
}

// Use one transport per lookup. Bootstrap, redirects and response bodies share
// the I/O budget, while queue waits are bounded only by the caller's deadline.
func NewTransport(base http.RoundTripper, protocol string, limit time.Duration) Transport {
	remaining := new(atomic.Int64)
	remaining.Store(int64(limit))
	return Transport{Base: base, Protocol: protocol, remaining: remaining}
}

type timedBody struct {
	io.ReadCloser
	finish func()
}

func (b timedBody) Close() error {
	defer b.finish()
	return b.ReadCloser.Close()
}

func (t Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.remaining != nil && t.remaining.Load() <= 0 {
		return nil, context.DeadlineExceeded
	}
	if err := Wait(r.Context(), t.Protocol, r.URL.Host); err != nil {
		return nil, err
	}
	finish := func() {}
	if t.remaining != nil {
		start := time.Now()
		ctx, cancel := context.WithTimeout(r.Context(), time.Duration(t.remaining.Load()))
		r = r.WithContext(ctx)
		finish = sync.OnceFunc(func() {
			cancel()
			t.remaining.Add(-int64(time.Since(start)))
		})
	}
	resp, err := t.Base.RoundTrip(r)
	if err != nil {
		finish()
		return nil, err
	}
	resp.Body = timedBody{http.MaxBytesReader(nil, resp.Body, 2*1024*1024), finish}
	if resp.StatusCode == 429 || resp.StatusCode == 503 {
		retryHeader := strings.TrimSpace(resp.Header.Get("Retry-After"))
		if retryHeader == "" && resp.StatusCode == 429 {
			retryHeader = "2"
		}
		RetryAfter(t.Protocol, r.URL.Host, retryHeader)
	}
	return resp, err
}
