package quobyte

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/eigenmannmartin/flashpin/internal/metrics"
)

const volUUID = "9a74d6ae-de7a-43cc-90a7-90cc9f4a0031"

// server answers each method with its result (a string is an error, a func gets
// the params) and records the params.
func server(t *testing.T, results map[string]any) (Client, map[string]any) {
	t.Helper()
	got := map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "admin" || p != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req struct {
			Method string `json:"method"`
			Params any    `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		got[req.Method] = req.Params
		resp := map[string]any{"jsonrpc": "2.0", "id": 1}
		switch res := results[req.Method].(type) {
		case string:
			resp["error"] = map[string]any{"code": -24, "message": res}
		case func(params any) any:
			resp["result"] = res(req.Params)
		default:
			resp["result"] = res
		}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL, "admin", "secret"), got
}

func roundTrip(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func TestVolumeUUID(t *testing.T) {
	c, got := server(t, map[string]any{
		"resolveTenantName": map[string]any{"tenant_id": "466277f1-873e-42f8-bb7f-ba9f3aea5c11"},
		"resolveVolumeName": map[string]any{"volume_uuid": volUUID},
	})
	ctx := context.Background()

	for handle, want := range map[string]string{
		"My Tenant|" + volUUID:                   volUUID,
		"My Tenant|dataset":                      volUUID,
		"My Tenant|dataset|subdir":               volUUID,
		"466277f1-873e-42f8-bb7f-ba9f3aea5c11|x": volUUID,
	} {
		if uuid, err := c.VolumeUUID(ctx, handle); err != nil || uuid != want {
			t.Errorf("VolumeUUID(%q) = %q, %v", handle, uuid, err)
		}
	}
	if _, err := c.VolumeUUID(ctx, "My Tenant|dataset"); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"volume_name": "dataset", "tenant_domain": "466277f1-873e-42f8-bb7f-ba9f3aea5c11"}
	if !reflect.DeepEqual(got["resolveVolumeName"], want) {
		t.Errorf("resolveVolumeName params = %v", got["resolveVolumeName"])
	}
	for _, bad := range []string{"", "tenant", "|volume", "tenant|"} {
		if _, err := c.VolumeUUID(ctx, bad); err == nil {
			t.Errorf("VolumeUUID(%q) did not fail", bad)
		}
	}
}

func TestSetLabelAndEnforcePlacement(t *testing.T) {
	c, got := server(t, map[string]any{
		"setLabels":  map[string]any{},
		"createTask": map[string]any{"task_id": "4"},
	})
	ctx := context.Background()

	if err := c.SetLabels(ctx, Labels{volUUID: {"tier": "flash"}}); err != nil {
		t.Fatal(err)
	}
	wantLabel := roundTrip(map[string]any{"label": []map[string]string{{
		"namespace": "SYSTEM", "entity_type": "VOLUME", "entity_id": volUUID, "name": "tier", "value": "flash",
	}}})
	if !reflect.DeepEqual(got["setLabels"], wantLabel) {
		t.Errorf("setLabels params = %v", got["setLabels"])
	}

	id, err := c.EnforcePlacement(ctx, []string{volUUID})
	if err != nil || id != "4" {
		t.Fatalf("EnforcePlacement = %q, %v", id, err)
	}
	wantTask := roundTrip(map[string]any{"task_type": "ENFORCE_PLACEMENT", "restrict_to_volumes": []string{volUUID}, "comment": "flashpin prewarm"})
	if !reflect.DeepEqual(got["createTask"], wantTask) {
		t.Errorf("createTask params = %v", got["createTask"])
	}
}

func TestTask(t *testing.T) {
	for state, want := range map[string]TaskState{
		"QUEUED": TaskRunning, "RUNNING": TaskRunning, "FINISHED": TaskFinished, "FAILED": TaskFailed, "CANCELED": TaskFailed,
	} {
		c, _ := server(t, map[string]any{"getTaskList": map[string]any{"tasks": []map[string]any{{"state": state, "error_message": "boom"}}}})
		got, reason, err := c.Task(context.Background(), "4")
		if err != nil || got != want || (want == TaskFailed) != (reason != "") {
			t.Errorf("state %s: got %s %q %v", state, got, reason, err)
		}
	}

	c, _ := server(t, map[string]any{"getTaskList": map[string]any{}})
	if _, _, err := c.Task(context.Background(), "4"); err == nil {
		t.Error("missing task did not fail")
	}
}

func TestTaskFinishedWithErrors(t *testing.T) {
	subtaskErrors := map[string][]map[string]any{
		"4.1": {{"description": "Volumes with unsatisfiable file replica placement requirements:", "item": []string{volUUID}}},
		"4.2": {},
	}
	c, _ := server(t, map[string]any{"getTaskList": func(params any) any {
		var tasks []map[string]any
		for _, id := range params.(map[string]any)["task_id"].([]any) {
			if id == "4" {
				tasks = append(tasks, map[string]any{"state": "FINISHED", "error_details": []any{}, "scope": []map[string]any{
					{"type": "TASK", "subject_id": []string{"4.1", "4.2"}},
					{"type": "VOLUME", "subject_id": []string{volUUID}},
				}})
				continue
			}
			tasks = append(tasks, map[string]any{"state": "FINISHED", "error_details": subtaskErrors[id.(string)]})
		}
		return map[string]any{"tasks": tasks}
	}})

	got, reason, err := c.Task(context.Background(), "4")
	want := "FINISHED with errors: Volumes with unsatisfiable file replica placement requirements " + volUUID
	if err != nil || got != TaskFailed || reason != want {
		t.Errorf("got %s %q %v", got, reason, err)
	}

	subtaskErrors["4.1"] = nil
	if got, _, err := c.Task(context.Background(), "4"); err != nil || got != TaskFinished {
		t.Errorf("without errors: got %s %v", got, err)
	}
}

func TestErrors(t *testing.T) {
	c, _ := server(t, map[string]any{"setLabels": "ENTITY_NOT_FOUND"})
	if err := c.SetLabels(context.Background(), Labels{volUUID: {"tier": "flash"}}); err == nil {
		t.Error("rpc error not returned")
	}

	unauthorized := New(c.(*client).url, "admin", "wrong")
	if err := unauthorized.SetLabels(context.Background(), Labels{volUUID: {"tier": "flash"}}); err == nil {
		t.Error("401 not returned")
	}

	unreachable := New("http://127.0.0.1:1", "admin", "secret")
	if _, err := unreachable.EnforcePlacement(context.Background(), []string{volUUID}); err == nil {
		t.Error("connection error not returned")
	}
}

func observed(method string) uint64 {
	m := &dto.Metric{}
	_ = metrics.QuobyteRequestDuration.WithLabelValues(method).(prometheus.Metric).Write(m)
	return m.GetHistogram().GetSampleCount()
}

func TestMetrics(t *testing.T) {
	c, _ := server(t, map[string]any{"setLabels": "ENTITY_NOT_FOUND", "getPolicyRules": map[string]any{}})
	ok := metrics.QuobyteRequests.WithLabelValues("getPolicyRules", "success")
	failed := metrics.QuobyteRequests.WithLabelValues("setLabels", "error")
	okBefore, failedBefore := testutil.ToFloat64(ok), testutil.ToFloat64(failed)
	timed := observed("getPolicyRules") + observed("setLabels")

	_ = c.Ping(context.Background())
	_ = c.SetLabels(context.Background(), Labels{volUUID: {"tier": "flash"}})

	if testutil.ToFloat64(ok) != okBefore+1 || testutil.ToFloat64(failed) != failedBefore+1 {
		t.Error("calls not counted by method and result")
	}
	if n := observed("getPolicyRules") + observed("setLabels") - timed; n != 2 {
		t.Errorf("%d calls timed, want 2", n)
	}
}

func TestCredentials(t *testing.T) {
	tests := []struct {
		name               string
		env                map[string]string
		wantID, wantSecret string
		wantErr            bool
	}{
		{
			name:   "user and password",
			env:    map[string]string{"QUOBYTE_USER": "admin", "QUOBYTE_PASSWORD": "pw"},
			wantID: "admin", wantSecret: "pw",
		},
		{
			name:   "access key",
			env:    map[string]string{"QUOBYTE_ACCESS_KEY_ID": "key", "QUOBYTE_ACCESS_KEY_SECRET": "s3cr3t"},
			wantID: "key", wantSecret: "s3cr3t",
		},
		{
			name: "access key wins",
			env: map[string]string{
				"QUOBYTE_ACCESS_KEY_ID": "key", "QUOBYTE_ACCESS_KEY_SECRET": "s3cr3t",
				"QUOBYTE_USER": "admin", "QUOBYTE_PASSWORD": "pw",
			},
			wantID: "key", wantSecret: "s3cr3t",
		},
		{
			name:    "half an access key",
			env:     map[string]string{"QUOBYTE_ACCESS_KEY_ID": "key", "QUOBYTE_USER": "admin", "QUOBYTE_PASSWORD": "pw"},
			wantErr: true,
		},
		{
			name:    "user without password",
			env:     map[string]string{"QUOBYTE_USER": "admin"},
			wantErr: true,
		},
		{
			name:    "nothing",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, secret, err := Credentials(func(k string) string { return tt.env[k] })
			if id != tt.wantID || secret != tt.wantSecret || (err != nil) != tt.wantErr {
				t.Errorf("got %q, %q, %v", id, secret, err)
			}
		})
	}
}

func TestDeleteLabelsAndVolumeLabels(t *testing.T) {
	other := "466277f1-873e-42f8-bb7f-ba9f3aea5c11"
	c, got := server(t, map[string]any{
		"deleteLabels":   map[string]any{},
		"getPolicyRules": map[string]any{},
		"getLabels": map[string]any{"label": []map[string]string{
			{"entity_type": "VOLUME", "entity_id": volUUID, "name": "flashpin", "value": "example.com"},
			{"entity_type": "VOLUME", "entity_id": volUUID, "name": "tier", "value": "flash"},
			{"entity_type": "VOLUME", "entity_id": other, "name": "tier", "value": "hdd"},
			{"entity_type": "TENANT", "entity_id": other, "name": "flashpin", "value": "example.com"},
		}},
	})
	ctx := context.Background()

	if err := c.DeleteLabels(ctx, map[string][]string{volUUID: {"tier", "flashpin"}, other: {"tier"}}); err != nil {
		t.Fatal(err)
	}
	want := roundTrip(map[string]any{"label": []map[string]string{
		{"namespace": "SYSTEM", "entity_type": "VOLUME", "entity_id": other, "name": "tier"},
		{"namespace": "SYSTEM", "entity_type": "VOLUME", "entity_id": volUUID, "name": "tier"},
		{"namespace": "SYSTEM", "entity_type": "VOLUME", "entity_id": volUUID, "name": "flashpin"},
	}})
	if !reflect.DeepEqual(got["deleteLabels"], want) {
		t.Errorf("deleteLabels params = %v", got["deleteLabels"])
	}

	labels, err := c.VolumeLabels(ctx)
	wantLabels := Labels{volUUID: {"flashpin": "example.com", "tier": "flash"}, other: {"tier": "hdd"}}
	if err != nil || !reflect.DeepEqual(labels, wantLabels) {
		t.Errorf("VolumeLabels = %v, %v", labels, err)
	}
	if want := roundTrip(map[string]any{"filter_entity_type": "VOLUME"}); !reflect.DeepEqual(got["getLabels"], want) {
		t.Errorf("getLabels params = %v", got["getLabels"])
	}

	if err := c.Ping(ctx); err != nil {
		t.Error(err)
	}
	if err := New(c.(*client).url, "admin", "wrong").Ping(ctx); err == nil {
		t.Error("ping with wrong credentials did not fail")
	}
}

func TestEmptyLabelBatches(t *testing.T) {
	c, got := server(t, map[string]any{})
	if err := c.SetLabels(context.Background(), Labels{}); err != nil {
		t.Error(err)
	}
	if err := c.DeleteLabels(context.Background(), nil); err != nil {
		t.Error(err)
	}
	if len(got) != 0 {
		t.Errorf("made calls %v", got)
	}
}

func TestPendingPlacements(t *testing.T) {
	c, got := server(t, map[string]any{"getTaskList": map[string]any{"tasks": []map[string]any{
		{"task_id": "29", "task_type": "ENFORCE_PLACEMENT", "state": "RUNNING", "scope": []map[string]any{
			{"type": "TASK", "subject_id": []string{"29.1"}},
			{"type": "VOLUME", "subject_id": []string{"vol-a", "vol-b"}},
		}},
		{"task_id": "30", "task_type": "ENFORCE_PLACEMENT", "state": "QUEUED", "scope": []map[string]any{
			{"type": "VOLUME", "subject_id": []string{"vol-c"}},
		}},
		{"task_id": "31", "task_type": "CLEANUP", "state": "QUEUED", "scope": []map[string]any{
			{"type": "VOLUME", "subject_id": []string{"vol-d"}},
		}},
		{"task_id": "32", "task_type": "ENFORCE_PLACEMENT", "state": "RUNNING", "owner_type": "HEALTH_MANAGER", "scope": []map[string]any{
			{"type": "VOLUME", "subject_id": []string{"vol-e"}},
		}},
		{"task_id": "33", "task_type": "ENFORCE_PLACEMENT", "state": "QUEUED", "owner_type": "USER", "scope": []map[string]any{
			{"type": "VOLUME", "subject_id": []string{"vol-f"}},
		}},
	}}})

	pending, err := c.PendingPlacements(context.Background())
	if want := map[string]string{"vol-a": "29", "vol-b": "29", "vol-c": "30", "vol-f": "33"}; err != nil || !reflect.DeepEqual(pending, want) {
		t.Errorf("PendingPlacements = %v, %v", pending, err)
	}
	want := roundTrip(map[string]any{"only_root_tasks": true, "task_state": []string{"QUEUED", "SCHEDULED", "RUNNING"}})
	if !reflect.DeepEqual(got["getTaskList"], want) {
		t.Errorf("getTaskList params = %v", got["getTaskList"])
	}
}

func TestVolumeSizes(t *testing.T) {
	c, got := server(t, map[string]any{"getVolumeList": map[string]any{"volume": []map[string]any{
		{"volume_uuid": "vol-a", "used_logical_space_bytes": 2199023255552, "used_disk_space_bytes": 6597069766656},
		{"volume_uuid": "vol-b", "used_logical_space_bytes": 0, "used_disk_space_bytes": 0},
	}}})

	sizes, err := c.VolumeSizes(context.Background(), []string{"vol-a", "vol-b"})
	if want := map[string]VolumeSize{"vol-a": {Data: 2 << 40, Disk: 6 << 40}, "vol-b": {}}; err != nil || !reflect.DeepEqual(sizes, want) {
		t.Errorf("VolumeSizes = %v, %v", sizes, err)
	}
	if want := roundTrip(map[string]any{"volume_uuid": []string{"vol-a", "vol-b"}}); !reflect.DeepEqual(got["getVolumeList"], want) {
		t.Errorf("getVolumeList params = %v", got["getVolumeList"])
	}
	if sizes, err := c.VolumeSizes(context.Background(), nil); err != nil || len(sizes) != 0 {
		t.Errorf("VolumeSizes(nil) = %v, %v", sizes, err)
	}
}

func TestFreeSpace(t *testing.T) {
	device := func(status, tag, content string, total, used int64) map[string]any {
		return map[string]any{"device_status": status, "device_tags": []string{tag}, "total_disk_space_bytes": total,
			"used_disk_space_bytes": used, "content": []map[string]any{{"content_type": content}}}
	}
	c, _ := server(t, map[string]any{"getDeviceList": map[string]any{"device_list": map[string]any{"devices": []map[string]any{
		device("ONLINE", "ssd", "DATA", 100, 30),
		device("ONLINE", "ssd", "DATA", 50, 10),
		device("ONLINE", "ssd", "DATA", 50, 60),
		device("OFFLINE", "ssd", "DATA", 100, 0),
		device("ONLINE", "ssd", "METADATA", 100, 0),
		device("ONLINE", "hdd", "DATA", 100, 0),
	}}}})

	if free, err := c.FreeSpace(context.Background(), "ssd"); err != nil || free != 110 {
		t.Errorf("FreeSpace = %d, %v; want 110", free, err)
	}
}
