package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"github.com/gofiber/fiber/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"typonamer/internal/testutil"
	"typonamer/jobs"
	"typonamer/lookup/lookuper"
	"typonamer/lookup/lookuperror"
	"typonamer/lookup/lookupinfo"
	"typonamer/scheduler"
	"typonamer/utils"
)

func TestQueryAPIAndTasks(t *testing.T) {
	r := testutil.Redis(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheduler.Init(ctx, r)
	scheduler.Tasks.Query = func(ctx context.Context, d, m string, timeout, retries int) lookupinfo.QueryResult {
		info := lookupinfo.DomainInfo{LookupType: "dns", Source: "fixture"}
		return lookuper.Result(d, info, lookuperror.ErrorNsNotFound)
	}
	done := make(chan error, 1)
	go func() { done <- scheduler.Tasks.Run(ctx) }()
	select {
	case <-scheduler.Tasks.Ready:
	case <-time.After(3 * time.Second):
		t.Fatal("worker startup")
	}
	defer func() {
		cancel()
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	token := "test-query-token-with-at-least-32-characters"
	t.Setenv("POWERWHOIS_QUERY_TOKEN", token)
	app := fiber.New()
	app.Route("/api", ApiRoute)
	var lastHeaders map[string][]string
	request := func(method, path string, body interface{}, authorized bool, key string) (int, []byte) {
		t.Helper()
		data, _ := json.Marshal(body)
		req := httptest.NewRequest(method, path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		if authorized {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("Idempotency-Key", key)
		resp, e := app.Test(req, 5000)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		lastHeaders = resp.Header
		raw, e := io.ReadAll(resp.Body)
		if e != nil {
			t.Fatal(e)
		}
		return resp.StatusCode, raw
	}
	if code, _ := request("GET", "/api/v1/tasks", nil, false, ""); code != 401 {
		t.Fatalf("anonymous access %d", code)
	}
	if code, _ := request("GET", "/api/admin/setting", nil, true, ""); code != 401 {
		t.Fatalf("query token elevated %d", code)
	}
	for _, arg := range []string{"name", "evidence"} {
		if code, _ := request("POST", "/api/v1/query", map[string]any{"domains": []string{"example.org"}, arg: ""}, true, ""); code != 400 {
			t.Fatal("task field accepted on synchronous endpoint", arg)
		}
	}
	req := jobs.Request{Domains: []string{"example.com", "example.org"}, Mode: "dns"}
	code, raw := request("POST", "/api/v1/query", req, true, "")
	if code != 200 {
		t.Fatalf("query %d %s", code, raw)
	}
	var direct struct {
		Items []lookupinfo.QueryResult `json:"items"`
	}
	json.Unmarshal(raw, &direct)
	if len(direct.Items) != 2 || direct.Items[0].Status != "unknown" {
		t.Fatalf("DNS misclassified: %s", raw)
	}
	code, raw = request("POST", "/api/v1/tasks", req, true, "once")
	var task jobs.Task
	json.Unmarshal(raw, &task)
	if code != 202 || task.ID == "" {
		t.Fatalf("create %d %s", code, raw)
	}
	code, replay := request("POST", "/api/v1/tasks", req, true, "once")
	var same jobs.Task
	json.Unmarshal(replay, &same)
	if code != 200 || same.ID != task.ID {
		t.Fatal("idempotency replay")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		current, e := scheduler.Tasks.Get(ctx, task.ID)
		if e == nil && current.State == "completed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	code, raw = request("GET", "/api/v1/tasks/"+task.ID+"/export?limit=100", nil, true, "")
	var page jobs.Page
	json.Unmarshal(raw, &page)
	if code != 200 || len(page.Items) != 2 {
		t.Fatalf("export %d %s", code, raw)
	}
	for i, item := range page.Items {
		if item.Domain != direct.Items[i].Domain || item.Status != direct.Items[i].Status || item.Source != direct.Items[i].Source {
			t.Fatal("query and task differ")
		}
	}
	code, csv := request("GET", "/api/v1/tasks/"+task.ID+"/export?format=csv", nil, true, "")
	if code != 200 || !bytes.Contains(csv, []byte("Queried At")) || !bytes.Contains(csv, []byte("unknown")) {
		t.Fatalf("CSV %d %s", code, csv)
	}
	if strings.Join(lastHeaders["X-Result-Count"], "") != "2" || strings.Join(lastHeaders["X-Task-Completed"], "") != "2" {
		t.Fatal("export result counts missing", lastHeaders)
	}
	if code, _ := request("GET", "/api/v1/tasks?limit=-1", nil, true, ""); code != 400 {
		t.Fatal("invalid pagination accepted")
	}
	if code, _ := request("POST", "/api/v1/tasks", map[string]interface{}{"domains": []string{"example.com"}, "register": true}, true, ""); code != 400 {
		t.Fatal("unknown field accepted")
	}
	if code, _ := request("POST", "/api/v1/tasks", jobs.Request{Domains: []string{"invalid"}}, true, ""); code != 400 {
		t.Fatal("invalid domain must return an input error")
	}
	if code, _ := request("POST", "/api/v1/typo", map[string]interface{}{"domain": "example.com", "types": []string{"skipLetter"}}, true, ""); code != 200 {
		t.Fatal("typo failed")
	}
	code, spec := request("GET", "/api/openapi.json", nil, false, "")
	if code != 200 || !json.Valid(spec) {
		t.Fatal("invalid OpenAPI")
	}
	if code, data := request("GET", "/api/v1/tasks/"+task.ID+"/results/0", nil, true, ""); code != 200 || !bytes.Contains(data, []byte("example.com")) {
		t.Fatal("individual evidence unavailable", code)
	}
	scheduler.Tasks.Query = func(context.Context, string, string, int, int) lookupinfo.QueryResult {
		return lookupinfo.QueryResult{Domain: "example.com", Status: "registered", RawResponse: strings.Repeat("x", 200000)}
	}
	code, raw = request("POST", "/api/v1/query", req, true, "")
	json.Unmarshal(raw, &direct)
	if code != 200 || !direct.Items[0].RawResponseTruncated || len(direct.Items[0].RawResponse) != 65536 {
		t.Fatal("unbounded synchronous evidence")
	}
	scheduler.Tasks.Query = func(context.Context, string, string, int, int) lookupinfo.QueryResult {
		return lookupinfo.QueryResult{Domain: "example.com", Status: "registered", NameServer: []string{strings.Repeat("x", 9*1024*1024)}}
	}
	if code, _ := request("POST", "/api/v1/query", req, true, ""); code != 413 {
		t.Fatal("oversized synchronous response accepted", code)
	}
}

func TestLegacyCSVExportAcrossPages(t *testing.T) {
	r := testutil.Redis(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheduler.Init(ctx, r)
	domains := make([]string, 1001)
	for i := range domains {
		domains[i] = fmt.Sprintf("row%d.com", i)
	}
	task, _, err := scheduler.Tasks.Create(ctx, jobs.Request{Domains: domains}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.SelectTask(task.ID); err != nil {
		t.Fatal(err)
	}
	items := []lookupinfo.QueryResult{}
	key := scheduler.Tasks.Prefix + "task:" + task.ID
	for _, index := range []int{0, 1000} {
		item := lookupinfo.QueryResult{Domain: domains[index], Order: index, Status: "error", QueryError: "first line\nsecond line"}
		data, _ := json.Marshal(item)
		if err := r.HSet(ctx, key+":results", index, data).Err(); err != nil {
			t.Fatal(err)
		}
		items = append(items, item)
	}
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	app := fiber.New()
	app.Get("/export", BulkCheckResultDownload)
	resp, err := app.Test(httptest.NewRequest("GET", "/export", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	want, _ := utils.ConvertQueryResultToCSV(items)
	if err != nil || resp.StatusCode != 200 || !bytes.Equal(data, append(utf8BomData, want...)) {
		t.Fatalf("CSV across two pages differs: %d, %v", resp.StatusCode, err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("temporary download left behind: %v, %v", files, err)
	}
}

func TestTaskFilteringMergeAndIntegrity(t *testing.T) {
	r := testutil.Redis(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheduler.Init(ctx, r)
	store := scheduler.Tasks
	token := strings.Repeat("t", 32)
	t.Setenv("POWERWHOIS_QUERY_TOKEN", token)
	app := fiber.New()
	app.Route("/api", ApiRoute)
	request := func(method, path, key string, want int) (http.Header, []byte) {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/tasks/"+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		resp, err := app.Test(req, 5000)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s: code %d want %d, %v %.200s", path, resp.StatusCode, want, err, body)
		}
		return resp.Header, body
	}
	complete := func(task jobs.Task, states []string) string {
		t.Helper()
		base := store.Prefix + "task:" + task.ID + ":"
		domains, err := r.LRange(ctx, base+"input", 0, -1).Result()
		if err != nil || len(domains) != len(states) {
			t.Fatal(err, len(domains), len(states))
		}
		pipe := r.Pipeline()
		for i, d := range domains {
			raw, _ := json.Marshal(lookupinfo.QueryResult{Order: i, Domain: d, Status: states[i], Registrar: " =unsafe, Inc.", QueriedAt: "2026-12-03T00:00:00Z", QueryError: "first\nsecond"})
			pipe.HSet(ctx, base+"results", i, raw)
			pipe.HIncrBy(ctx, base+"counts", states[i], 1)
		}
		task.State = "completed"
		data, _ := json.Marshal(task)
		pipe.Set(ctx, base+"meta", data, 0)
		pipe.ZRem(ctx, store.Prefix+"queued", task.ID)
		if _, err = pipe.Exec(ctx); err != nil {
			t.Fatal(err)
		}
		return base
	}
	var names, states []string
	for i := 0; i < 1771; i++ {
		names = append(names, fmt.Sprintf("domain%d.com", i))
		switch {
		case i < 1000:
			states = append(states, "registered")
		case i == 1000 || i == 1770:
			states = append(states, "timeout")
		default:
			states = append(states, "not_found")
		}
	}
	parent, _, err := store.Create(ctx, jobs.Request{Domains: names, Evidence: "exceptions", Name: "  audit  "}, "original")
	if err != nil {
		t.Fatal(err)
	}
	base := complete(parent, states)
	h, _ := request("GET", parent.ID, "", 200)
	if !strings.Contains(h.Get("X-Task-Features"), "retry-idempotency") {
		t.Fatal("missing advertised features")
	}
	for _, filter := range []string{"", "bad", "unknown,,timeout"} {
		request("GET", parent.ID+"/results?status="+filter, "", 400)
	}
	_, body := request("GET", parent.ID+"/results?status=not_found,%20not_found&limit=1000", "", 200)
	var page jobs.Page
	if err = json.Unmarshal(body, &page); err != nil || len(page.Items) != 0 || page.NextOffset != 1000 || page.MatchedTotal == nil || *page.MatchedTotal != 769 || len(page.Statuses) != 1 {
		t.Fatal(err, page)
	}
	registrarPath := parent.ID + "/export?format=csv&limit=1&status=registered"
	h, plain := request("GET", registrarPath, "", 200)
	plainRows, e := csv.NewReader(bytes.NewReader(plain)).ReadAll()
	if e != nil || len(plainRows) != 2 || slices.Contains(plainRows[0], "Registrar") || h.Get("X-Include-Registrar") != "" {
		t.Fatal("standard export changed", e)
	}
	_, off := request("GET", registrarPath+"&includeRegistrar=false", "", 200)
	if !bytes.Equal(plain, off) {
		t.Fatal("explicitly disabled registrar changed CSV")
	}
	h, extra := request("GET", registrarPath+"&includeRegistrar=true", "", 200)
	enhanced, e := csv.NewReader(bytes.NewReader(extra)).ReadAll()
	if e != nil || len(enhanced) != 2 || !slices.Equal(enhanced[0], append(plainRows[0], "Registrar")) || !slices.Equal(enhanced[1], append(plainRows[1], "' =unsafe, Inc.")) || h.Get("X-Include-Registrar") != "true" || h.Get("X-Result-Statuses") != "registered" {
		t.Fatal("invalid enhanced CSV", e, enhanced, h)
	}
	request("GET", registrarPath+"&includeRegistrar=yes", "", 400)
	request("GET", registrarPath+"&includeRegistrar=true&retryTaskId="+parent.ID, "", 400)
	request("GET", parent.ID+"/export?format=json&includeRegistrar=true", "", 400)
	h, body = request("GET", parent.ID+"/export?format=csv&status=unknown", "", 200)
	emptyRows, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
	if err != nil || len(emptyRows) != 1 || h.Get("X-Result-Count") != "0" || h.Get("X-Matched-Total") != "0" || h.Get("X-Next-Offset") != "1000" {
		t.Fatal("empty CSV page must carry header and progress", len(emptyRows), h, err)
	}
	h, body = request("GET", parent.ID+"/export?format=csv&status=not_found&offset=1000&limit=1000", "", 200)
	rows, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
	if err != nil || len(rows) != 770 || h.Get("X-Result-Statuses") != "not_found" || h.Get("X-Matched-Total") != "769" || h.Get("X-Next-Offset") != "-1" || h.Get("X-Export-Verified") != "page" {
		t.Fatal(err, len(rows), h)
	}
	_, body = request("POST", parent.ID+"/retry", "attempt", 200)
	var child jobs.Task
	if err = json.Unmarshal(body, &child); err != nil || child.ParentTaskID != parent.ID || child.Total != 2 || child.Evidence != "exceptions" {
		t.Fatal(child, err)
	}
	_, body = request("POST", parent.ID+"/retry", "attempt", 200)
	var replay jobs.Task
	if err = json.Unmarshal(body, &replay); err != nil || replay.ID != child.ID {
		t.Fatal("retry duplicated", err)
	}
	request("POST", child.ID+"/retry", "attempt", 409)
	request("POST", parent.ID+"/retry", "original", 409)
	merge := parent.ID + "/export?format=csv&limit=1000&retryTaskId=" + child.ID
	request("GET", merge, "", 409)
	childBase := complete(child, []string{"registered", "timeout"})
	request("GET", merge+"&status=timeout", "", 400)
	h, _ = request("GET", merge, "", 200)
	if h.Get("X-Next-Offset") != "1000" || h.Get("X-Next-Child-Offset") != "0" {
		t.Fatal(h)
	}
	h, body = request("GET", merge+"&offset=1000&childOffset=0", "", 200)
	rows, err = csv.NewReader(bytes.NewReader(body)).ReadAll()
	if err != nil || len(rows) != 772 || h.Get("X-Replaced-Count") != "2" || h.Get("X-Remaining-Errors") != "1" || h.Get("X-Next-Child-Offset") != "2" || h.Get("X-Next-Offset") != "-1" {
		t.Fatal(err, len(rows), h)
	}
	n := len(rows[0])
	domain := slices.Index(rows[0], "Domain")
	if domain < 0 || rows[1][domain] != names[1000] || rows[1][n-3] != "timeout" || rows[1][n-2] != child.ID || rows[2][n-2] != parent.ID || rows[771][domain] != names[1770] {
		t.Fatal("wrong parent order or provenance")
	}
	if err := r.LSet(ctx, childBase+"input", 0, "other.com").Err(); err != nil {
		t.Fatal(err)
	}
	request("GET", merge+"&offset=1000&childOffset=0", "", 409)
	if err = r.HDel(ctx, base+"results", "0").Err(); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"csv", "json"} {
		h, body = request("GET", parent.ID+"/export?format="+format, "", 409)
		if h.Get("X-Export-Consistency") == "complete" || !bytes.Contains(body, []byte("task_inconsistent")) {
			t.Fatal(h, string(body))
		}
	}
	request("GET", parent.ID+"/results/1", "", 200)
	request("GET", parent.ID+"/results/0", "", 409)
	if err = r.HSet(ctx, base+"results", "0", r.HGet(ctx, base+"results", "1").Val()).Err(); err != nil {
		t.Fatal(err)
	}
	request("GET", parent.ID+"/export?format=csv", "", 409)
}
