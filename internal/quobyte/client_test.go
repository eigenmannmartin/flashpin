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

func TestOnlyACleanlyFinishedMigrationCountsAsSucceeded(t *testing.T) {
	for name, tc := range map[string]struct {
		state               string
		success, failure    float64
		finished, succeeded bool
	}{
		"still running":           {"RUNNING", 0.5, 0, false, false},
		"finished":                {"FINISHED", 1, 0, true, true},
		"failed half way":         {"FAILED", 0.3, 0, true, false},
		"failed at full progress": {"FAILED", 1, 0, true, false},
		"finished with failures":  {"FINISHED", 1, 0.1, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"tasks": []any{
					map[string]any{"state": tc.state, "progress": map[string]any{"success_fraction": tc.success, "failure_fraction": tc.failure}},
				}}})
			}))
			defer srv.Close()
			ws, err := New(srv.URL, "u", "p").WarmStatus(context.Background(), "1")
			if err != nil || ws.Finished != tc.finished || ws.Succeeded != tc.succeeded {
				t.Fatalf("want finished=%v succeeded=%v, got %+v (err %v)", tc.finished, tc.succeeded, ws, err)
			}
		})
	}
}

func TestAnotherTierIsNotMistakenForSSD(t *testing.T) {
	srv := httptest.NewServer(fakequobyte.New())
	defer srv.Close()
	c, ctx := New(srv.URL, "admin", "quobyte"), context.Background()
	if err := c.SetPlacement(ctx, "vol", "tier", "hdd"); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.HasPlacement(ctx, "vol", "tier", "ssd"); err != nil || ok {
		t.Fatalf("tier=hdd must not count as tier=ssd (ok %v, err %v)", ok, err)
	}
}

func TestQuobyteErrorsAreSurfaced(t *testing.T) {
	srv := httptest.NewServer(fakequobyte.New())
	defer srv.Close()
	ctx := context.Background()

	if err := New(srv.URL, "admin", "wrong").SetPlacement(ctx, "v", "tier", "ssd"); err == nil {
		t.Fatal("wrong credentials must be an error")
	}
	var qe *Error
	if err := New(srv.URL, "admin", "quobyte").Call(ctx, "noSuchMethod", map[string]any{}, nil); !errors.As(err, &qe) || qe.Code == 0 {
		t.Fatalf("a JSON-RPC error must carry Quobyte's error code, got %v", err)
	}
}
