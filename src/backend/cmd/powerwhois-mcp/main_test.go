package main

import (
	"context"
	"encoding/json"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"net/http"
	"net/http/httptest"
	"testing"
	"typonamer/client"
)

func TestMCPToolContract(t *testing.T) {
	fixture := `{"id":"shared-task","state":"completed","items":[{"domain":"example.com","status":"unknown","source":"fixture"}]}`
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer query-credential" {
			t.Error("missing query credential")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Task-Features", "retry-idempotency,status-filter")
		if r.Method == "POST" && r.Header.Get("Idempotency-Key") != "same" {
			t.Error("missing key")
		}
		switch r.URL.Path {
		case "/api/v1/tasks":
			var body map[string]any
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["idempotencyKey"] != nil || body["name"] != "inbox" || body["evidence"] != "none" || len(body["domains"].([]any)) != 1 {
				t.Errorf("unexpected body %v", body)
			}
		case "/api/v1/tasks/shared-task/export", "/api/v1/tasks/shared-task/results":
			if r.URL.Query().Get("status") != "unknown,error" {
				t.Error("missing status")
			}
			w.Write([]byte(`{"statuses":["unknown","error"],"matchedTotal":0,"items":[]}`))
			return
		}
		w.Write([]byte(fixture))
	}))
	defer api.Close()
	server := newServer(&client.Client{URL: api.URL, Token: "query-credential", HTTP: api.Client()})
	a, b := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, e := server.Connect(ctx, a, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer ss.Close()
	cs, e := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, b, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer cs.Close()
	list, e := cs.ListTools(ctx, nil)
	if e != nil || len(list.Tools) != 11 {
		t.Fatalf("tools: %v %v", list, e)
	}
	for _, tool := range list.Tools {
		if tool.Name == "register" || tool.Name == "delete_task" || tool.Name == "update_settings" {
			t.Fatal("privileged tool exposed")
		}
	}
	result, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_task", Arguments: map[string]interface{}{"id": "shared-task"}})
	if e != nil || result.IsError || result.StructuredContent == nil {
		t.Fatalf("structured result: %+v %v", result, e)
	}
	for name, args := range map[string]map[string]interface{}{
		"create_task":  {"domains": []string{"example.org"}, "name": "inbox", "evidence": "none", "idempotencyKey": "same"},
		"retry_task":   {"id": "shared-task", "idempotencyKey": "same"},
		"results_task": {"id": "shared-task", "status": "unknown,error"},
		"export_task":  {"id": "shared-task", "status": "unknown, error,unknown"},
	} {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError || res.StructuredContent == nil {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
	}
	bad, e := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_task", Arguments: map[string]interface{}{"id": 123}})
	if e == nil && (bad == nil || !bad.IsError) {
		t.Fatal("invalid parameter type accepted")
	}
}
