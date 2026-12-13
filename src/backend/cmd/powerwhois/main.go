package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"time"
	"typonamer/client"
)

const help = `PowerWhois: vendor-neutral domain queries. JSON is written only to stdout.
Usage:
  powerwhois query [--mode whois|dns|mixed|proxy] [options] domain...
  powerwhois typo --domain example.com --types skipLetter,doubleLetter [--tlds net,org]
  powerwhois tasks create [--name LABEL] [--evidence all|exceptions|none] [options] domain...
  powerwhois tasks list [--offset 0 --limit 100]
  powerwhois tasks get|pause|resume|cancel --id TASK_ID
  powerwhois tasks retry --id TASK_ID [--key KEY]
  powerwhois tasks wait --id TASK_ID [--interval 2]
  powerwhois tasks results|export --id TASK_ID [--offset 0 --limit 1000] [--status not_found,unknown]
  powerwhois tasks export --id TASK_ID --format csv [--all] [--status not_found]
Options (flags precede domain arguments):
  --file PATH       One domain per line; - reads stdin (also accepts positional domains).
  --concurrency N   Workers (default 15, bounded by server configuration).
  --timeout N       Overall seconds per domain including retries (default 30, maximum 120).
  --retries N       Transient-query retries (default 0, maximum 5).
  --key STRING      Reuse after a lost create/retry response. Unkeyed retries create new tasks.
  --name LABEL      Task name (up to 80 characters).
  --evidence MODE   Raw response retention: all (default), exceptions, none. Omitted data is unrecoverable.
  --interval N      Poll every 1..3600 seconds (default 2).
  --status LIST     Comma-separated: registered, not_found, unknown, timeout, error.
  --all             Verified completed CSV only. Write to a temporary file and keep only on exit 0.
  --json           Explicit JSON output (the default); errors go to stderr.
Credentials: POWERWHOIS_QUERY_TOKEN or POWERWHOIS_TOKEN_FILE. Never pass a secret as a flag.
Server: POWERWHOIS_URL (default http://127.0.0.1:8080); remote URLs require HTTPS.
Examples:
  powerwhois query --mode dns example.com example.org
  powerwhois tasks create --file domains.txt --mode mixed --key inventory-2026-11-03
  powerwhois tasks results --id TASK_ID --limit 1000
  powerwhois tasks export --id TASK_ID --format csv --offset 0 --limit 1000 > results-page.csv
Long tasks continue on the server after this process exits. Page cursors use input indexes;
active pages may be empty. Re-read from offset 0 after completion for a complete export.
CSV pages write nextOffset=N to stderr. Pass N as --offset; -1 marks the last page.
Exit: 0 success; 2 usage/input; 3 authentication; 4 not found; 5 conflict; 6 wait stopped before completion; 1 transport/server.
A successful query can contain timeout/error results; inspect each result's status.
`

func run(args []string, in io.Reader, out, errOut io.Writer) int {
	return runContext(context.Background(), args, in, out, errOut)
}

func runContext(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, help)
		return 0
	}
	command := args[0]
	args = args[1:]
	action := ""
	if command == "tasks" {
		if len(args) == 0 {
			fmt.Fprint(errOut, help)
			return 2
		}
		action = args[0]
		args = args[1:]
	}
	fs := flag.NewFlagSet("powerwhois", flag.ContinueOnError)
	fs.SetOutput(errOut)
	mode := fs.String("mode", "whois", "query mode")
	file := fs.String("file", "", "input file or -")
	id := fs.String("id", "", "task ID")
	key := fs.String("key", "", "idempotency key")
	domain := fs.String("domain", "", "typo domain")
	types := fs.String("types", "skipLetter", "comma-separated typo types")
	tlds := fs.String("tlds", "", "comma-separated suffixes")
	concurrency := fs.Int("concurrency", 0, "workers (default set by server)")
	timeout := fs.Int("timeout", 30, "seconds per domain")
	retries := fs.Int("retries", 0, "retry count")
	offset := fs.Int("offset", 0, "input-index cursor")
	limit := fs.Int("limit", 100, "page size")
	format := fs.String("format", "json", "json or csv")
	name := fs.String("name", "", "task name")
	evidence := fs.String("evidence", "", "raw response retention")
	status := fs.String("status", "", "comma-separated statuses")
	all := fs.Bool("all", false, "verified CSV export")
	interval := fs.Int("interval", 2, "poll interval in seconds")
	fs.Bool("json", true, "JSON output")
	fs.Usage = func() { fmt.Fprint(errOut, help) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	provided := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { provided[f.Name] = true })
	*status = client.ResultStatuses(*status)
	if (provided["name"] || provided["evidence"]) && action != "create" ||
		provided["status"] && (action != "results" && action != "export" || *status == "") ||
		provided["interval"] && (action != "wait" || *interval < 1 || *interval > 3600) ||
		*all && (action != "export" || *format != "csv" || provided["offset"]) ||
		provided["key"] && (action != "create" && action != "retry" || strings.TrimSpace(*key) == "") {
		fmt.Fprintln(errOut, "invalid task options; see --help")
		return 2
	}
	method, path := "GET", ""
	var body interface{}
	switch {
	case command == "query" || command == "tasks" && action == "create":
		domains := append([]string{}, fs.Args()...)
		if *file != "" {
			reader := in
			if *file != "-" {
				f, e := os.Open(*file)
				if e != nil {
					fmt.Fprintln(errOut, "cannot read input file")
					return 2
				}
				defer f.Close()
				reader = f
			}
			scanner := bufio.NewScanner(reader)
			scanner.Buffer(make([]byte, 4096), 4096)
			for scanner.Scan() {
				line := strings.TrimPrefix(strings.TrimSpace(scanner.Text()), "\ufeff")
				if line != "" {
					domains = append(domains, line)
				}
				if len(domains) > 1000000 {
					fmt.Fprintln(errOut, "too many domains")
					return 2
				}
			}
			if scanner.Err() != nil {
				fmt.Fprintln(errOut, "input contains unreadable or overlong lines")
				return 2
			}
		}
		if len(domains) == 0 {
			fmt.Fprintln(errOut, "supply domains or --file")
			return 2
		}
		method = "POST"
		path = "/query"
		if command == "tasks" {
			path = "/tasks"
		}
		params := map[string]interface{}{"domains": domains, "mode": *mode, "timeout": *timeout, "retries": *retries}
		if *concurrency != 0 {
			params["concurrency"] = *concurrency
		}
		if *name != "" {
			params["name"] = *name
		}
		if *evidence != "" {
			params["evidence"] = *evidence
		}
		body = params
	case command == "typo":
		method = "POST"
		path = "/typo"
		suffixes := []string{}
		if *tlds != "" {
			suffixes = strings.Split(*tlds, ",")
		}
		body = map[string]interface{}{"domain": *domain, "types": strings.Split(*types, ","), "tlds": suffixes}
	case command == "tasks":
		if action == "list" {
			path = "/tasks"
		} else {
			if *id == "" {
				fmt.Fprintln(errOut, "--id required")
				return 2
			}
			path = "/tasks/" + url.PathEscape(*id)
		}
		switch action {
		case "get", "wait":
		case "list", "results", "export":
			if *all {
				break
			}
			if action != "list" {
				path += "/" + action
			}
			path += fmt.Sprintf("?offset=%d&limit=%d", *offset, *limit)
			if *status != "" {
				path += "&status=" + url.QueryEscape(*status)
			}
			if action == "export" {
				path += "&format=" + url.QueryEscape(*format)
			}
		case "pause", "resume", "cancel", "retry":
			method = "POST"
			path += "/" + action
		default:
			fmt.Fprintln(errOut, "unknown tasks command")
			return 2
		}
	default:
		fmt.Fprintln(errOut, "unknown command; use --help")
		return 2
	}
	c, e := client.FromEnv()
	if e != nil {
		fmt.Fprintln(errOut, e)
		return 2
	}
	var data []byte
	var headers http.Header
	exit := 0
	switch {
	case *all:
		e = exportAll(ctx, c, path, *status, *limit, out, errOut)
		if e == nil {
			return 0
		}
	case action == "wait":
		data, exit, e = waitTask(ctx, c, path, time.Duration(*interval)*time.Second)
	default:
		data, headers, e = c.DoWithHeaders(ctx, method, path, body, *key)
	}
	if e != nil {
		fmt.Fprintln(errOut, e)
		var apiErr *client.Error
		if errors.As(e, &apiErr) {
			switch apiErr.Status {
			case 400, 413, 422:
				return 2
			case 401, 403:
				return 3
			case 404:
				return 4
			case 409:
				return 5
			}
		}
		return 1
	}
	csv := command == "tasks" && action == "export" && *format == "csv"
	nextOffset := -1
	if csv {
		nextOffset, e = strconv.Atoi(headers.Get("X-Next-Offset"))
		if e != nil || (nextOffset != -1 && nextOffset <= *offset) {
			fmt.Fprintln(errOut, "server returned an invalid CSV pagination cursor")
			return 1
		}
	} else {
		if !json.Valid(data) {
			fmt.Fprintln(errOut, "server returned invalid JSON")
			return 1
		}
		data = append(data, '\n')
	}
	if n, err := out.Write(data); err != nil || n != len(data) {
		fmt.Fprintln(errOut, "output write failed")
		return 1
	}
	if csv {
		fmt.Fprintf(errOut, "nextOffset=%d\n", nextOffset)
	}
	return exit
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	code := runContext(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	cancel()
	os.Exit(code)
}

func waitTask(ctx context.Context, c *client.Client, path string, interval time.Duration) ([]byte, int, error) {
	for {
		data, h, err := c.DoWithHeaders(ctx, http.MethodGet, path, nil, "")
		delay := interval
		if err != nil {
			var apiErr *client.Error
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests {
				return nil, 1, err
			}
			raw := strings.TrimSpace(h.Get("Retry-After"))
			if n, e := strconv.ParseUint(raw, 10, 32); e == nil {
				delay = max(delay, time.Duration(n)*time.Second)
			} else if until, e := http.ParseTime(raw); e == nil {
				delay = max(delay, time.Until(until))
			}
		} else {
			var task struct{ State string }
			if json.Unmarshal(data, &task) != nil {
				return nil, 1, errors.New("invalid task response")
			}
			switch task.State {
			case "completed":
				return data, 0, nil
			case "paused", "canceled", "failed":
				return data, 6, nil
			case "running", "queued":
			default:
				return nil, 1, errors.New("unexpected task state")
			}
		}
		select {
		case <-ctx.Done():
			return nil, 1, ctx.Err()
		case <-time.After(delay):
		}
	}
}

func exportAll(ctx context.Context, c *client.Client, path, status string, limit int, out, progress io.Writer) error {
	data, h, err := c.DoWithHeaders(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return err
	}
	var task struct {
		State            string
		Total, Completed int
		Counts           map[string]int
	}
	if !slices.Contains(strings.Split(h.Get("X-Task-Features"), ","), "verified-export") {
		return errors.New("server lacks verified export; upgrade the server or use single-page export")
	}
	if json.Unmarshal(data, &task) != nil || task.State != "completed" || task.Total < 1 || task.Total != task.Completed {
		return errors.New("--all requires a completed task with consistent totals")
	}
	expected := task.Total
	if status != "" {
		expected = 0
		for _, s := range strings.Split(status, ",") {
			expected += task.Counts[s]
		}
	}
	var columns []string
	written := 0
	for offset := 0; offset != -1; {
		uri := fmt.Sprintf("%s/export?format=csv&offset=%d&limit=%d", path, offset, limit)
		if status != "" {
			uri += "&status=" + url.QueryEscape(status)
		}
		page, h, err := c.DoWithHeaders(ctx, http.MethodGet, uri, nil, "")
		if err != nil {
			return err
		}
		total := strconv.Itoa(task.Total)
		if h.Get("X-Task-State") != "completed" || h.Get("X-Task-Total") != total || h.Get("X-Task-Completed") != total ||
			h.Get("X-Export-Consistency") != "complete" || h.Get("X-Export-Verified") != "page" ||
			(status != "" && h.Get("X-Matched-Total") != strconv.Itoa(expected)) {
			return errors.New("inconsistent or unverified export metadata")
		}
		next, err := strconv.Atoi(h.Get("X-Next-Offset"))
		if err != nil || next != -1 && (next <= offset || next >= task.Total) {
			return errors.New("invalid CSV pagination cursor")
		}
		// Validate records with the CSV parser, then forward original bytes to preserve quoted CRLFs.
		page = bytes.TrimPrefix(page, []byte("\ufeff"))
		reader := csv.NewReader(bytes.NewReader(page))
		header, err := reader.Read()
		if err != nil || columns != nil && !slices.Equal(columns, header) {
			return errors.New("missing or changed CSV header")
		}
		if columns == nil {
			columns = header
		} else {
			page = page[reader.InputOffset():]
		}
		rows, err := reader.ReadAll()
		span := next - offset
		if next == -1 {
			span = task.Total - offset
		}
		written += len(rows)
		if err != nil || h.Get("X-Result-Count") != strconv.Itoa(len(rows)) || len(rows) > limit || len(rows) > span ||
			status == "" && len(rows) != span || written > expected || next == -1 && written != expected {
			return errors.New("CSV records do not match verified result counts")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(page) > 0 {
			if page[len(page)-1] != '\n' {
				page = append(page, '\n')
			}
			if n, e := out.Write(page); e != nil || n != len(page) {
				return errors.New("CSV output write failed")
			}
		}
		fmt.Fprintf(progress, "exported=%d/%d nextOffset=%d\n", written, expected, next)
		offset = next
	}
	return nil
}
