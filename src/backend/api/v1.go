package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/csv"
	"encoding/json"
	"errors"
	"github.com/gofiber/fiber/v2"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"typonamer/jobs"
	"typonamer/lookup/lookupinfo"
	"typonamer/scheduler"
	"typonamer/typo"
	"typonamer/utils"
)

func apiError(c *fiber.Ctx, status int, code, message string) error {
	return c.Status(status).JSON(fiber.Map{"error": fiber.Map{"code": code, "message": message}})
}
func QueryAuth(c *fiber.Ctx) error {
	token := strings.TrimPrefix(c.Get("Authorization"), "Bearer ")
	if token == "" || token == c.Get("Authorization") {
		return apiError(c, 401, "unauthorized", "Bearer token required")
	}
	expected := os.Getenv("POWERWHOIS_QUERY_TOKEN")
	if len(expected) >= 32 {
		gotSum := sha256.Sum256([]byte(token))
		expSum := sha256.Sum256([]byte(expected))
		if subtle.ConstantTimeCompare(gotSum[:], expSum[:]) == 1 {
			return c.Next()
		}
	}
	valid, _ := ValidateToken(token)
	if valid {
		return c.Next()
	}
	return apiError(c, 401, "unauthorized", "invalid or expired credential")
}
func decode(c *fiber.Ctx, v interface{}) error {
	d := json.NewDecoder(bytes.NewReader(c.Body()))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return errors.New("expected one JSON object")
	}
	return nil
}
func taskError(c *fiber.Ctx, err error) error {
	if errors.Is(err, jobs.ErrInconsistent) {
		return apiError(c, 409, "task_inconsistent", err.Error())
	}
	if errors.Is(err, jobs.ErrControlUnconfirmed) {
		return apiError(c, 503, "control_unconfirmed", err.Error())
	}
	if errors.Is(err, jobs.ErrResultTooLarge) {
		return apiError(c, 413, "result_too_large", err.Error())
	}
	if errors.Is(err, jobs.ErrNoRetryResults) || errors.Is(err, jobs.ErrInvalidRequest) {
		return apiError(c, 400, "invalid_request", err.Error())
	}
	if errors.Is(err, jobs.ErrNotFound) {
		return apiError(c, 404, "not_found", "task not found")
	}
	if errors.Is(err, jobs.ErrConflict) {
		return apiError(c, 409, "conflict", err.Error())
	}
	return apiError(c, 503, "storage_unavailable", "task storage unavailable; retry with the same idempotency key")
}
func pageParams(c *fiber.Ctx) (int, int, error) {
	offset, e := strconv.Atoi(c.Query("offset", "0"))
	if e != nil || offset < 0 {
		return 0, 0, errors.New("invalid offset")
	}
	limit, e := strconv.Atoi(c.Query("limit", "100"))
	if e != nil || limit < 1 || limit > 1000 {
		return 0, 0, errors.New("limit must be 1..1000")
	}
	return offset, limit, nil
}

const taskFeatures = "retry-idempotency,status-filter,merge-csv,evidence,verified-export,registrar-csv"

func resultStatuses(c *fiber.Ctx) ([]string, error) {
	var statuses []string
	for _, value := range c.Context().QueryArgs().PeekMulti("status") {
		for _, part := range strings.Split(string(value), ",") {
			status := strings.TrimSpace(part)
			if !jobs.ValidStatus(status) {
				return nil, errors.New("invalid result status")
			}
			if !slices.Contains(statuses, status) {
				statuses = append(statuses, status)
			}
		}
	}
	return statuses, nil
}

func V1Routes(router fiber.Router) {
	router.Get("/openapi.json", func(c *fiber.Ctx) error { return c.Type("json").Send(openAPISpec) })
	v := router.Group("/v1", QueryAuth)
	v.Post("/query", func(c *fiber.Ctx) error {
		var query struct {
			jobs.Request
			Name     json.RawMessage `json:"name"`
			Evidence json.RawMessage `json:"evidence"`
		}
		if err := decode(c, &query); err != nil {
			return apiError(c, 400, "invalid_request", err.Error())
		}
		if query.Evidence != nil || query.Name != nil {
			return apiError(c, 400, "invalid_request", "name and evidence are for persistent tasks only")
		}
		r := query.Request
		if len(r.Domains) > 100 {
			return apiError(c, 400, "invalid_request", "use tasks for more than 100 domains")
		}
		normalized, err := jobs.Normalize(r)
		if err != nil {
			return apiError(c, 400, "invalid_request", err.Error())
		}
		r = normalized
		ctx, cancel := context.WithTimeout(c.UserContext(), 120*time.Second)
		defer cancel()
		result := make([]lookupinfo.QueryResult, len(r.Domains))
		var responseBytes atomic.Int64
		var responseTooLarge atomic.Bool
		var wg sync.WaitGroup
		work := make(chan int)
		for i := 0; i < min(r.Concurrency, len(r.Domains)); i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for index := range work {
					item := scheduler.Tasks.Query(ctx, r.Domains[index], r.Mode, r.Timeout, r.Retries)
					item.Order = index
					// Full evidence is retrieved from durable tasks; synchronous responses stay bounded.
					if len(item.RawResponse) > 65536 {
						item.RawResponse = item.RawResponse[:65536]
						item.RawResponseTruncated = true
					}
					encoded, _ := json.Marshal(item)
					if responseBytes.Add(int64(len(encoded))) > 8*1024*1024 {
						responseTooLarge.Store(true)
						cancel()
						continue
					}
					result[index] = item
				}
			}()
		}
		for i := range r.Domains {
			work <- i
		}
		close(work)
		wg.Wait()
		if responseTooLarge.Load() {
			return apiError(c, 413, "response_too_large", "use durable tasks and paged results for large responses")
		}
		return c.JSON(fiber.Map{"items": result})
	})
	v.Post("/typo", func(c *fiber.Ctx) error {
		var r typo.Request
		if err := decode(c, &r); err != nil {
			return apiError(c, 400, "invalid_request", err.Error())
		}
		result, err := typo.Generate(r)
		if err != nil {
			return apiError(c, 400, "invalid_request", err.Error())
		}
		return c.JSON(result)
	})
	v.Post("/tasks", func(c *fiber.Ctx) error {
		var r jobs.Request
		if err := decode(c, &r); err != nil {
			return apiError(c, 400, "invalid_request", err.Error())
		}
		key := c.Get("Idempotency-Key")
		t, reused, err := scheduler.Tasks.Create(c.UserContext(), r, key)
		if err != nil {
			return taskError(c, err)
		}
		code := 202
		if reused {
			code = 200
		}
		return c.Status(code).JSON(t)
	})
	v.Get("/tasks", func(c *fiber.Ctx) error {
		offset, limit, err := pageParams(c)
		if err != nil {
			return apiError(c, 400, "invalid_request", err.Error())
		}
		tasks, err := scheduler.Tasks.ListPage(c.UserContext(), offset, limit)
		if err != nil {
			return taskError(c, err)
		}
		c.Set("X-Task-Features", taskFeatures)
		return c.JSON(tasks)
	})
	v.Get("/tasks/:id", func(c *fiber.Ctx) error {
		t, err := scheduler.Tasks.Get(c.UserContext(), c.Params("id"))
		if err != nil {
			return taskError(c, err)
		}
		c.Set("X-Task-Features", taskFeatures)
		return c.JSON(t)
	})
	v.Get("/tasks/:id/results", func(c *fiber.Ctx) error {
		offset, limit, err := pageParams(c)
		if err != nil {
			return apiError(c, 400, "invalid_request", err.Error())
		}
		statuses, err := resultStatuses(c)
		if err != nil {
			return apiError(c, 400, "invalid_request", err.Error())
		}
		t, err := scheduler.Tasks.Get(c.UserContext(), c.Params("id"))
		if err != nil {
			return taskError(c, err)
		}
		p, err := scheduler.Tasks.ReadPage(c.UserContext(), t, offset, limit, c.QueryBool("includeRaw", false), statuses)
		if err != nil {
			return taskError(c, err)
		}
		return c.JSON(p)
	})
	v.Get("/tasks/:id/results/:index", func(c *fiber.Ctx) error {
		index, e := strconv.Atoi(c.Params("index"))
		if e != nil || index < 0 {
			return apiError(c, 400, "invalid_request", "invalid result index")
		}
		item, e := scheduler.Tasks.Result(c.UserContext(), c.Params("id"), index)
		if e != nil {
			return taskError(c, e)
		}
		return c.JSON(item)
	})
	v.Post("/tasks/:id/:action", func(c *fiber.Ctx) error {
		action := c.Params("action")
		var t jobs.Task
		var err error
		if action == "retry" {
			t, err = scheduler.Tasks.RetryFailed(c.UserContext(), c.Params("id"), c.Get("Idempotency-Key"))
		} else if action == "pause" || action == "resume" || action == "cancel" {
			t, err = scheduler.Tasks.Control(c.UserContext(), c.Params("id"), action)
		} else {
			return apiError(c, 404, "not_found", "unknown task action")
		}
		if err != nil {
			return taskError(c, err)
		}
		return c.JSON(t)
	})
	v.Get("/tasks/:id/export", func(c *fiber.Ctx) error {
		format := c.Query("format", "json")
		if format != "json" && format != "csv" {
			return apiError(c, 400, "invalid_request", "format must be json or csv")
		}
		t, err := scheduler.Tasks.Get(c.UserContext(), c.Params("id"))
		if err != nil {
			return taskError(c, err)
		}
		// Export is paged too: bounded memory and a stable input-index cursor during active tasks.
		offset, limit, err := pageParams(c)
		if err != nil {
			return apiError(c, 400, "invalid_request", err.Error())
		}
		statuses, err := resultStatuses(c)
		if err != nil {
			return apiError(c, 400, "invalid_request", err.Error())
		}
		args := c.Context().QueryArgs()
		merge := args.Has("retryTaskId")
		registrar := c.Query("includeRegistrar")
		if args.Has("includeRegistrar") && (format != "csv" || merge || (registrar != "true" && registrar != "false") || len(args.PeekMulti("includeRegistrar")) != 1) {
			return apiError(c, 400, "invalid_request", "includeRegistrar must be true or false and requires a non-merged CSV export")
		}
		if merge && (format != "csv" || len(statuses) > 0 || c.Query("retryTaskId") == "") || !merge && args.Has("childOffset") {
			return apiError(c, 400, "invalid_request", "retryTaskId requires unfiltered CSV")
		}
		p, err := scheduler.Tasks.ReadPage(c.UserContext(), t, offset, limit, format != "csv", statuses)
		if err != nil {
			return taskError(c, err)
		}
		filename := "powerwhois-" + t.ID + "." + format
		var data []byte
		if merge {
			childOffset, e := strconv.Atoi(c.Query("childOffset", "0"))
			if e != nil || childOffset < 0 || offset >= t.Total || childOffset > offset || (offset > 0 && !args.Has("childOffset")) {
				return apiError(c, 400, "invalid_request", "invalid parent or child offset")
			}
			child, e := scheduler.Tasks.Get(c.UserContext(), c.Query("retryTaskId"))
			if e != nil {
				return taskError(c, e)
			}
			data, err = mergedCSV(c, t, child, &p, childOffset)
			if errors.Is(err, jobs.ErrConflict) {
				return apiError(c, 409, "retry_mismatch", "select a completed direct retry matching every failed, unknown and timed out input in order")
			}
			filename = "powerwhois-" + t.ID[:min(8, len(t.ID))] + "-" + child.ID[:min(8, len(child.ID))] + "-merged.csv"
		} else if format == "csv" {
			data, err = utils.ConvertQueryResultToCSV(p.Items, registrar == "true")
			if err == nil && registrar == "true" {
				c.Set("X-Include-Registrar", "true")
			}
		}
		if err != nil {
			return taskError(c, err)
		}
		if p.MatchedTotal != nil {
			c.Set("X-Result-Statuses", strings.Join(statuses, ","))
			c.Set("X-Matched-Total", strconv.Itoa(*p.MatchedTotal))
		}
		c.Set("X-Task-Total", strconv.Itoa(t.Total))
		c.Set("X-Task-State", t.State)
		c.Set("X-Export-Consistency", "partial")
		if t.State == "completed" {
			c.Set("X-Export-Consistency", "complete")
			c.Set("X-Export-Verified", "page")
		}
		c.Set("X-Next-Offset", strconv.Itoa(p.NextOffset))
		c.Set("X-Result-Count", strconv.Itoa(len(p.Items)))
		c.Set("X-Task-Completed", strconv.Itoa(t.Completed))
		c.Set("Content-Disposition", `attachment; filename="`+filename+`"`)
		if format == "json" {
			return c.JSON(p)
		}
		return c.Type("csv").Send(data)
	})
	router.Post("/admin/tasks/:id/select", LoginRequired(), func(c *fiber.Ctx) error {
		if err := scheduler.SelectTask(c.Params("id")); err != nil {
			return taskError(c, err)
		}
		return c.SendStatus(204)
	})
}

// Each page is a merge of two ordered streams. A short child page leaves the
// first unconsumed parent slot (and its child) for the next pair of cursors.
func mergedCSV(c *fiber.Ctx, parent, child jobs.Task, p *jobs.Page, childOffset int) ([]byte, error) {
	expected := parent.Counts["unknown"] + parent.Counts["error"] + parent.Counts["timeout"]
	if parent.State != "completed" || child.State != "completed" || child.ParentTaskID != parent.ID || child.Mode != parent.Mode || child.Total != expected || childOffset > child.Total || child.Total-childOffset > parent.Total-p.Offset {
		return nil, jobs.ErrConflict
	}
	needed := 0
	for _, r := range p.Items {
		if jobs.Retryable(r.Status) {
			needed++
		}
	}
	if childOffset+needed > child.Total {
		return nil, jobs.ErrConflict
	}
	var retry jobs.Page
	if needed == 0 {
		if err := scheduler.Tasks.VerifyCompleted(c.UserContext(), child); err != nil {
			return nil, err
		}
	} else {
		var err error
		retry, err = scheduler.Tasks.ReadPage(c.UserContext(), child, childOffset, needed, false, nil)
		if err != nil {
			return nil, err
		}
	}
	seen := make(map[string]bool, needed)
	original := make([]string, len(p.Items))
	used, remaining := 0, 0
	for i, r := range p.Items {
		original[i] = r.Status
		if !jobs.Retryable(r.Status) {
			continue
		}
		if used == len(retry.Items) {
			p.NextOffset = r.Order
			p.Items = p.Items[:i]
			break
		}
		replacement := retry.Items[used]
		if replacement.Domain != r.Domain || seen[r.Domain] {
			return nil, jobs.ErrConflict
		}
		seen[r.Domain] = true
		replacement.Order = r.Order
		p.Items[i] = replacement
		used++
		if jobs.Retryable(replacement.Status) {
			remaining++
		}
	}
	if p.NextOffset < 0 && childOffset+used != child.Total {
		return nil, jobs.ErrConflict
	}

	// Reuse the canonical header, quoting and spreadsheet-safe field encoding.
	raw, err := utils.ConvertQueryResultToCSV(p.Items)
	if err != nil {
		return nil, err
	}
	rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
	if err != nil || len(rows) != len(p.Items)+1 {
		return nil, jobs.ErrInconsistent
	}
	date := slices.Index(rows[0], "Queried At")
	if date < 0 {
		return nil, jobs.ErrInconsistent
	}
	rows[0] = append(rows[0], "Original Status", "Source Task ID", "Retried At")
	for i, row := range rows[1:] {
		source, retried := parent.ID, ""
		if jobs.Retryable(original[i]) {
			source, retried = child.ID, row[date]
		}
		rows[i+1] = append(row, original[i], source, retried)
	}
	var out bytes.Buffer
	if err = csv.NewWriter(&out).WriteAll(rows); err != nil {
		return nil, err
	}
	c.Set("X-Parent-Task-Id", parent.ID)
	c.Set("X-Retry-Task-Id", child.ID)
	c.Set("X-Retry-Total", strconv.Itoa(child.Total))
	c.Set("X-Next-Child-Offset", strconv.Itoa(childOffset+used))
	c.Set("X-Replaced-Count", strconv.Itoa(used))
	c.Set("X-Remaining-Errors", strconv.Itoa(remaining))
	return out.Bytes(), nil
}
