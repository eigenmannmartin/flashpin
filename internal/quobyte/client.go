package quobyte

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/eigenmannmartin/flashpin/internal/metrics"
)

type TaskState string

const (
	TaskRunning  TaskState = "RUNNING"
	TaskFinished TaskState = "FINISHED"
	TaskFailed   TaskState = "FAILED"
)

type Client interface {
	VolumeUUID(ctx context.Context, handle string) (string, error)
	SetLabels(ctx context.Context, labels Labels) error
	// DeleteLabels deletes the named labels of each volume.
	DeleteLabels(ctx context.Context, names map[string][]string) error
	// VolumeLabels returns the labels of all volumes; Quobyte can't filter them.
	VolumeLabels(ctx context.Context) (Labels, error)
	EnforcePlacement(ctx context.Context, volumeUUIDs []string) (taskID string, err error)
	Task(ctx context.Context, taskID string) (TaskState, string, error)
	// Ping makes an authenticated call without side effects.
	Ping(ctx context.Context) error
	// PendingPlacements maps volumes to the placement task a user, not Quobyte's health manager, started for them.
	PendingPlacements(ctx context.Context) (map[string]string, error)
	VolumeSizes(ctx context.Context, volumeUUIDs []string) (map[string]VolumeSize, error)
	// FreeSpace returns the free bytes on the online data devices with the tag.
	FreeSpace(ctx context.Context, deviceTag string) (int64, error)
}

type VolumeSize struct {
	// Data is what the files hold, Disk what they take on devices, replicas included.
	Data, Disk int64
}

func Credentials(getenv func(string) string) (id, secret string, err error) {
	if id, secret = getenv("QUOBYTE_ACCESS_KEY_ID"), getenv("QUOBYTE_ACCESS_KEY_SECRET"); id != "" || secret != "" {
		if id == "" || secret == "" {
			return "", "", fmt.Errorf("QUOBYTE_ACCESS_KEY_ID and QUOBYTE_ACCESS_KEY_SECRET must be set together")
		}
		return id, secret, nil
	}
	if id, secret = getenv("QUOBYTE_USER"), getenv("QUOBYTE_PASSWORD"); id == "" || secret == "" {
		return "", "", fmt.Errorf("set QUOBYTE_ACCESS_KEY_ID and QUOBYTE_ACCESS_KEY_SECRET, or QUOBYTE_USER and QUOBYTE_PASSWORD")
	}
	return id, secret, nil
}

func New(apiURL, user, password string) Client {
	// A connection per call follows the API service to its current pods.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableKeepAlives = true
	return &client{url: apiURL, user: user, password: password, http: &http.Client{Timeout: 10 * time.Second, Transport: transport}}
}

type client struct {
	url, user, password string
	http                *http.Client
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-([0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12}$`)

func (c *client) VolumeUUID(ctx context.Context, handle string) (string, error) {
	parts := strings.Split(handle, "|")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("volume handle %q is not tenant|volume", handle)
	}
	tenant, volume := parts[0], parts[1]
	if uuidRE.MatchString(volume) {
		return volume, nil
	}
	if !uuidRE.MatchString(tenant) {
		var t struct {
			TenantID string `json:"tenant_id"`
		}
		if err := c.call(ctx, "resolveTenantName", map[string]any{"tenant_name": tenant}, &t); err != nil {
			return "", err
		}
		tenant = t.TenantID
	}
	var v struct {
		VolumeUUID string `json:"volume_uuid"`
	}
	err := c.call(ctx, "resolveVolumeName", map[string]any{"volume_name": volume, "tenant_domain": tenant}, &v)
	return v.VolumeUUID, err
}

type label struct {
	Namespace  string `json:"namespace"`
	EntityType string `json:"entity_type"`
	EntityID   string `json:"entity_id"`
	Name       string `json:"name"`
	Value      string `json:"value,omitempty"`
}

func volumeLabel(volumeUUID, name, value string) label {
	return label{Namespace: "SYSTEM", EntityType: "VOLUME", EntityID: volumeUUID, Name: name, Value: value}
}

// Labels maps volume UUIDs to their label names and values.
type Labels map[string]map[string]string

func (c *client) SetLabels(ctx context.Context, labels Labels) error {
	var l []label
	for _, v := range slices.Sorted(maps.Keys(labels)) {
		for _, name := range slices.Sorted(maps.Keys(labels[v])) {
			l = append(l, volumeLabel(v, name, labels[v][name]))
		}
	}
	if len(l) == 0 {
		return nil
	}
	return c.call(ctx, "setLabels", map[string]any{"label": l}, nil)
}

func (c *client) DeleteLabels(ctx context.Context, names map[string][]string) error {
	var l []label
	for _, v := range slices.Sorted(maps.Keys(names)) {
		for _, name := range names[v] {
			l = append(l, volumeLabel(v, name, ""))
		}
	}
	if len(l) == 0 {
		return nil
	}
	return c.call(ctx, "deleteLabels", map[string]any{"label": l}, nil)
}

func (c *client) VolumeLabels(ctx context.Context) (Labels, error) {
	var resp struct {
		Label []label `json:"label"`
	}
	if err := c.call(ctx, "getLabels", map[string]any{"filter_entity_type": "VOLUME"}, &resp); err != nil {
		return nil, err
	}
	labels := Labels{}
	for _, l := range resp.Label {
		if l.EntityType != "VOLUME" {
			continue
		}
		if labels[l.EntityID] == nil {
			labels[l.EntityID] = map[string]string{}
		}
		labels[l.EntityID][l.Name] = l.Value
	}
	return labels, nil
}

func (c *client) VolumeSizes(ctx context.Context, volumeUUIDs []string) (map[string]VolumeSize, error) {
	sizes := map[string]VolumeSize{}
	if len(volumeUUIDs) == 0 {
		return sizes, nil
	}
	var resp struct {
		Volume []struct {
			UUID string `json:"volume_uuid"`
			Data int64  `json:"used_logical_space_bytes"`
			Disk int64  `json:"used_disk_space_bytes"`
		} `json:"volume"`
	}
	if err := c.call(ctx, "getVolumeList", map[string]any{"volume_uuid": volumeUUIDs}, &resp); err != nil {
		return nil, err
	}
	for _, v := range resp.Volume {
		sizes[v.UUID] = VolumeSize{Data: v.Data, Disk: v.Disk}
	}
	return sizes, nil
}

func (c *client) FreeSpace(ctx context.Context, deviceTag string) (int64, error) {
	var resp struct {
		DeviceList struct {
			Devices []struct {
				Status  string   `json:"device_status"`
				Tags    []string `json:"device_tags"`
				Total   int64    `json:"total_disk_space_bytes"`
				Used    int64    `json:"used_disk_space_bytes"`
				Content []struct {
					Type string `json:"content_type"`
				} `json:"content"`
			} `json:"devices"`
		} `json:"device_list"`
	}
	if err := c.call(ctx, "getDeviceList", map[string]any{}, &resp); err != nil {
		return 0, err
	}
	var free int64
	for _, d := range resp.DeviceList.Devices {
		data := false
		for _, content := range d.Content {
			data = data || content.Type == "DATA"
		}
		if d.Status == "ONLINE" && data && slices.Contains(d.Tags, deviceTag) && d.Total > d.Used {
			free += d.Total - d.Used
		}
	}
	return free, nil
}

func (c *client) Ping(ctx context.Context) error {
	return c.call(ctx, "getPolicyRules", map[string]any{}, nil)
}

func (c *client) EnforcePlacement(ctx context.Context, volumeUUIDs []string) (string, error) {
	var resp struct {
		TaskID string `json:"task_id"`
	}
	err := c.call(ctx, "createTask", map[string]any{
		"task_type":           "ENFORCE_PLACEMENT",
		"restrict_to_volumes": volumeUUIDs,
		"comment":             "flashpin prewarm",
	}, &resp)
	return resp.TaskID, err
}

type task struct {
	ID           string `json:"task_id"`
	Type         string `json:"task_type"`
	State        string `json:"state"`
	OwnerType    string `json:"owner_type"`
	ErrorMessage string `json:"error_message"`
	ErrorDetails []struct {
		Description string   `json:"description"`
		Item        []string `json:"item"`
	} `json:"error_details"`
	Scope []struct {
		Type      string   `json:"type"`
		SubjectID []string `json:"subject_id"`
	} `json:"scope"`
}

func (c *client) PendingPlacements(ctx context.Context) (map[string]string, error) {
	var resp struct {
		Tasks []task `json:"tasks"`
	}
	err := c.call(ctx, "getTaskList", map[string]any{
		"only_root_tasks": true,
		"task_state":      []string{"QUEUED", "SCHEDULED", "RUNNING"},
	}, &resp)
	if err != nil {
		return nil, err
	}
	pending := map[string]string{}
	for _, t := range resp.Tasks {
		if t.Type != "ENFORCE_PLACEMENT" || t.OwnerType == "HEALTH_MANAGER" {
			continue
		}
		for _, s := range t.Scope {
			if s.Type == "VOLUME" {
				for _, v := range s.SubjectID {
					pending[v] = t.ID
				}
			}
		}
	}
	return pending, nil
}

func (c *client) tasks(ctx context.Context, ids []string) ([]task, error) {
	var resp struct {
		Tasks []task `json:"tasks"`
	}
	if err := c.call(ctx, "getTaskList", map[string]any{"task_id": ids}, &resp); err != nil {
		return nil, err
	}
	return resp.Tasks, nil
}

func (c *client) Task(ctx context.Context, taskID string) (TaskState, string, error) {
	tasks, err := c.tasks(ctx, []string{taskID})
	if err != nil {
		return "", "", err
	}
	if len(tasks) == 0 {
		return "", "", fmt.Errorf("task %s not found", taskID)
	}
	switch t := tasks[0]; t.State {
	case "FAILED", "CANCELED":
		return TaskFailed, fmt.Sprintf("%s: %s", t.State, t.ErrorMessage), nil
	case "FINISHED":
	default:
		return TaskRunning, "", nil
	}

	// Placement tasks finish even if files could not be placed; subtasks tell.
	var subtasks []string
	for _, s := range tasks[0].Scope {
		if s.Type == "TASK" {
			subtasks = append(subtasks, s.SubjectID...)
		}
	}
	if len(subtasks) > 0 {
		more, err := c.tasks(ctx, subtasks)
		if err != nil {
			return "", "", err
		}
		tasks = append(tasks, more...)
	}
	var errs []string
	for _, t := range tasks {
		for _, d := range t.ErrorDetails {
			errs = append(errs, strings.TrimSuffix(d.Description, ":")+" "+strings.Join(d.Item, ", "))
		}
	}
	if len(errs) > 0 {
		return TaskFailed, "FINISHED with errors: " + strings.Join(errs, "; "), nil
	}
	return TaskFinished, "", nil
}

func (c *client) call(ctx context.Context, method string, params, result any) (err error) {
	defer func(start time.Time) {
		metrics.QuobyteRequestDuration.WithLabelValues(method).Observe(time.Since(start).Seconds())
		metrics.QuobyteRequests.WithLabelValues(method, metrics.Result(err)).Inc()
	}(time.Now())
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(c.user, c.password)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", method, resp.Status)
	}
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	if out.Error != nil {
		return fmt.Errorf("%s: %s (%d)", method, out.Error.Message, out.Error.Code)
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(out.Result, result)
}
