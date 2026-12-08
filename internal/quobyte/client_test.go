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

func TestFailedMigrationIsNeverReportedAsSucceeded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"tasks": []any{
			map[string]any{"state": "FAILED", "progress": map[string]any{"success_fraction": 1.0}},
		}}})
	}))
	defer srv.Close()
	ws, err := New(srv.URL, "u", "p").WarmStatus(context.Background(), "1")
	if err != nil || !ws.Finished || ws.Succeeded {
		t.Fatalf("a FAILED task is finished but not succeeded, got %+v (err %v)", ws, err)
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
