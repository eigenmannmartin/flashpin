package quobyte

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/eigenmannmartin/quobyte-flashpin-operator/test/fakequobyte"
)

func TestPlacementRoundTrip(t *testing.T) {
	srv := httptest.NewServer(fakequobyte.New())
	defer srv.Close()
	c := New(srv.URL, "admin", "quobyte")
	ctx := context.Background()

	if err := c.SetPlacement(ctx, "v1", "tier", "ssd"); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.HasPlacement(ctx, "v1", "tier", "ssd"); err != nil || !ok {
		t.Fatalf("HasPlacement = %v, %v", ok, err)
	}
	id, err := c.EnforcePlacement(ctx, "v1")
	if err != nil || id == "" {
		t.Fatalf("EnforcePlacement = %q, %v", id, err)
	}
	ws, _ := c.WarmStatus(ctx, id)
	if ws == nil || ws.Finished {
		t.Fatalf("first poll should be running: %+v", ws)
	}
	ws, _ = c.WarmStatus(ctx, id)
	ws, _ = c.WarmStatus(ctx, id)
	if !ws.Finished || !ws.Succeeded || ws.Fraction != 1 {
		t.Fatalf("expected finished: %+v", ws)
	}
	if ws, _ := c.WarmStatus(ctx, "nope"); ws != nil {
		t.Fatalf("unknown task should be nil, got %+v", ws)
	}
	if err := c.RemovePlacement(ctx, "v1", "tier", "ssd"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := c.HasPlacement(ctx, "v1", "tier", "ssd"); ok {
		t.Fatal("label should be gone")
	}
}

func TestErrorsAndAuth(t *testing.T) {
	srv := httptest.NewServer(fakequobyte.New())
	defer srv.Close()
	if err := New(srv.URL, "admin", "wrong").SetPlacement(context.Background(), "v", "k", "v"); err == nil {
		t.Fatal("expected auth failure")
	}
	var qe *Error
	if err := New(srv.URL, "admin", "quobyte").Call(context.Background(), "bogus", map[string]any{}, nil); !errors.As(err, &qe) || qe.Code != -32601 {
		t.Fatalf("expected JSON-RPC error, got %v", err)
	}
}

func TestWarmStatusFailureState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"tasks": []any{
			map[string]any{"state": "FAILED", "progress": map[string]any{"success_fraction": 0.4}},
		}}})
	}))
	defer srv.Close()
	ws, err := New(srv.URL, "u", "p").WarmStatus(context.Background(), "1")
	if err != nil || !ws.Finished || ws.Succeeded {
		t.Fatalf("FAILED must be finished and not succeeded: %+v %v", ws, err)
	}
}
