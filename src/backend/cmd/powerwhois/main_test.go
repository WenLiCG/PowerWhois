package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCLIContract(t *testing.T) {
	token := "test-query-token-with-at-least-32-characters"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("missing authentication")
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/tasks/exported/export" {
			w.Header().Set("Content-Type", "text/csv")
			offset := r.URL.Query().Get("offset")
			if next, ok := map[string]string{"0": "37", "37": "-1", "38": "oops", "39": "39"}[offset]; ok {
				w.Header().Set("X-Next-Offset", next)
			}
			w.Write([]byte("Domain\nexample.com\n"))
			return
		}
		if r.URL.Path == "/api/v1/tasks/missing" {
			w.WriteHeader(404)
			w.Write([]byte(`{"error":{"code":"not_found","message":"task not found"}}`))
			return
		}
		if r.Method == "POST" {
			var body struct {
				Domains     []string `json:"domains"`
				Concurrency int      `json:"concurrency"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			if len(body.Domains) != 2 {
				t.Errorf("stdin parse: %v", body.Domains)
			}
			if body.Concurrency != 0 {
				t.Errorf("CLI overrode server default concurrency: %d", body.Concurrency)
			}
			if r.Header.Get("Idempotency-Key") != "reconnect" {
				t.Error("lost idempotency key")
			}
		}
		w.Write([]byte(`{"id":"same-task","state":"queued"}`))
	}))
	defer server.Close()
	t.Setenv("POWERWHOIS_URL", server.URL)
	t.Setenv("POWERWHOIS_QUERY_TOKEN", token)
	var out, errOut bytes.Buffer
	if code := run([]string{"tasks", "create", "--file", "-", "--key", "reconnect"}, bytes.NewBufferString("example.com\nexample.org\n"), &out, &errOut); code != 0 || !json.Valid(out.Bytes()) || errOut.Len() != 0 {
		t.Fatalf("stdout contract: %d %s %s", code, out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"tasks", "get", "--id", "missing"}, nil, &out, &errOut); code != 4 || out.Len() != 0 || errOut.Len() == 0 {
		t.Fatal("exit/error contract")
	}
	offset := "0"
	for _, next := range []string{"37", "-1"} {
		out.Reset()
		errOut.Reset()
		if code := run([]string{"tasks", "export", "--id", "exported", "--format", "csv", "--offset", offset}, nil, &out, &errOut); code != 0 || out.String() != "Domain\nexample.com\n" || errOut.String() != "nextOffset="+next+"\n" {
			t.Fatalf("CSV or cursor differs: exit %d, stdout %q, stderr %q", code, out.String(), errOut.String())
		}
		offset = strings.TrimPrefix(strings.TrimSpace(errOut.String()), "nextOffset=")
	}
	for _, bad := range []string{"38", "39", "40"} {
		out.Reset()
		errOut.Reset()
		if code := run([]string{"tasks", "export", "--id", "exported", "--format", "csv", "--offset", bad}, nil, &out, &errOut); code != 1 || out.Len() != 0 || !strings.Contains(errOut.String(), "cursor") {
			t.Fatalf("unusable CSV cursor accepted at %s", bad)
		}
	}
}

func TestVerifiedFilteredCSV(t *testing.T) {
	const header = "Domain,Status,Notes\r\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/export") {
			w.Header().Set("X-Task-Features", "verified-export,status-filter")
			fmt.Fprint(w, "{\"state\":\"completed\",\"total\":1001,\"completed\":1001,\"counts\":{\"registered\":1000,\"unknown\":1}}")
			return
		}
		q := r.URL.Query()
		offset, _ := strconv.Atoi(q.Get("offset"))
		status := q.Get("status")
		if status != "" {
			w.Header().Set("X-Result-Statuses", status)
			w.Header().Set("X-Matched-Total", map[string]string{"unknown": "1", "error": "0"}[status])
		}
		next := min(1001, offset+500)
		var data strings.Builder
		data.WriteString("\ufeff" + header)
		n := 0
		for i := offset; i < next; i++ {
			state := "registered"
			if i == 1000 {
				state = "unknown"
			}
			if status != "" && status != state {
				continue
			}
			fmt.Fprintf(&data, "%d.example,%s,\"中文,\r\n多行\"\r\n", i, state)
			n++
		}
		if next == 1001 {
			next = -1
		}
		if offset == 500 && strings.Contains(r.URL.Path, "/bad/") {
			next = 500
		}
		if offset == 500 && strings.Contains(r.URL.Path, "/missing/") {
			n++
		}
		for k, v := range map[string]string{"X-Task-State": "completed", "X-Task-Total": "1001", "X-Task-Completed": "1001", "X-Export-Consistency": "complete", "X-Export-Verified": "page", "X-Result-Count": strconv.Itoa(n), "X-Next-Offset": strconv.Itoa(next)} {
			w.Header().Set(k, v)
		}
		fmt.Fprint(w, data.String())
	}))
	defer server.Close()
	t.Setenv("POWERWHOIS_TOKEN_FILE", "")
	t.Setenv("POWERWHOIS_QUERY_TOKEN", strings.Repeat("q", 32))
	t.Setenv("POWERWHOIS_URL", server.URL)
	for _, tc := range []struct {
		id, status string
		want       int
	}{{"ok", "", 1001}, {"ok", "unknown, unknown", 1}, {"ok", "error", 0}, {"bad", "", -1}, {"missing", "", -1}} {
		var stdout, stderr bytes.Buffer
		args := []string{"tasks", "export", "--id", tc.id, "--all", "--format", "csv", "--limit", "1000"}
		if tc.status != "" {
			args = append(args, "--status", tc.status)
		}
		code := run(args, nil, &stdout, &stderr)
		if tc.want < 0 {
			if code == 0 {
				t.Fatalf("accepted bad second page %s", tc.id)
			}
			continue
		}
		rows, err := csv.NewReader(bytes.NewReader(stdout.Bytes())).ReadAll()
		if err != nil || code != 0 || len(rows) != tc.want+1 || strings.Count(stdout.String(), header) != 1 || strings.Count(stdout.String(), "中文,\r\n多行") != tc.want {
			t.Fatalf("%+v code=%d rows=%d %s %v", tc, code, len(rows), &stderr, err)
		}
	}
	args := []string{"tasks", "export", "--id", "ok", "--all", "--format", "csv", "--limit", "1000"}
	if run(append(args, "--offset", "0"), nil, io.Discard, io.Discard) != 2 {
		t.Fatal("explicit offset accepted")
	}
	if run(args, nil, failedWriter{}, io.Discard) == 0 {
		t.Fatal("write failure ignored")
	}
}

type failedWriter struct{}

func (failedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestWaitAndRetrySafety(t *testing.T) {
	var retried, polled atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/")
		if id != "old" {
			w.Header().Set("X-Task-Features", "retry-idempotency")
		}
		if strings.HasSuffix(id, "/retry") {
			retried.Add(1)
			if r.Header.Get("Idempotency-Key") != "same" {
				t.Error("missing retry key")
			}
		}
		switch id {
		case "401", "404", "409":
			status, _ := strconv.Atoi(id)
			w.WriteHeader(status)
			return
		case "poll":
			if polled.Add(1) == 1 {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(429)
				return
			}
			id = "completed"
		}
		fmt.Fprintf(w, "{\"state\":%q}", id)
	}))
	defer server.Close()
	t.Setenv("POWERWHOIS_TOKEN_FILE", "")
	t.Setenv("POWERWHOIS_QUERY_TOKEN", strings.Repeat("q", 32))
	t.Setenv("POWERWHOIS_URL", server.URL)
	for id, code := range map[string]int{"poll": 0, "paused": 6, "canceled": 6, "failed": 6, "401": 3, "404": 4, "409": 5} {
		var out bytes.Buffer
		got := run([]string{"tasks", "wait", "--id", id, "--interval", "1"}, nil, &out, io.Discard)
		if got != code || ((code == 0 || code == 6) && !json.Valid(out.Bytes())) {
			t.Fatalf("%s exit %d stdout %q", id, got, &out)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if runContext(ctx, []string{"tasks", "wait", "--id", "running"}, nil, io.Discard, io.Discard) == 0 {
		t.Fatal("cancellation ignored")
	}
	for id, code := range map[string]int{"old": 1, "parent": 0} {
		if got := run([]string{"tasks", "retry", "--id", id, "--key", "same"}, nil, io.Discard, io.Discard); got != code {
			t.Fatalf("%s exit %d", id, got)
		}
	}
	if retried.Load() != 1 {
		t.Fatal("unexpected resubmission")
	}
	if run([]string{"tasks", "results", "--id", "old", "--status", "unknown"}, nil, io.Discard, io.Discard) == 0 {
		t.Fatal("ignored filter accepted")
	}
}
