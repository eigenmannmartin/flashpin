// Package quobyte is a thin client for the Quobyte JSON-RPC management API,
// limited to the calls the flash pre-warm controller needs.
package quobyte

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	enforcePlacementTask = "ENFORCE_PLACEMENT"
	entityTypeVolume     = "VOLUME"
	labelNamespace       = "SYSTEM"
)

var (
	successStates = map[string]bool{"COMPLETE": true, "COMPLETED": true, "DONE": true, "FINISHED": true, "SUCCEEDED": true}
	failureStates = map[string]bool{"FAILED": true, "CANCELED": true, "CANCELLED": true, "ERROR": true, "ABORTED": true}
)

// API is the subset of Quobyte operations the controllers use.
type API interface {
	SetPlacement(ctx context.Context, volumeID, key, value string) error
	RemovePlacement(ctx context.Context, volumeID, key, value string) error
	HasPlacement(ctx context.Context, volumeID, key, value string) (bool, error)
	EnforcePlacement(ctx context.Context, volumeID string) (string, error)
	// WarmStatus returns nil when the task is unknown (Quobyte GCs finished tasks).
	WarmStatus(ctx context.Context, taskID string) (*WarmStatus, error)
}

// WarmStatus is the progress of an ENFORCE_PLACEMENT task.
type WarmStatus struct {
	State      string
	Fraction   float64
	EtaSeconds *int64
	Finished   bool
	Succeeded  bool
}

// Error is a JSON-RPC level error returned by Quobyte.
type Error struct {
	Method  string
	Code    int
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("quobyte %s failed (code %d): %s", e.Method, e.Code, e.Message)
}

// Client talks JSON-RPC 2.0 over HTTP with basic auth.
type Client struct {
	URL      string
	User     string
	Password string
	HTTP     *http.Client
}

func New(url, user, password string) *Client {
	return &Client{URL: strings.TrimRight(url, "/"), User: user, Password: password,
		HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// Call executes one JSON-RPC method and decodes its result into out (may be nil).
func (c *Client) Call(ctx context.Context, method string, params, out any) error {
	body, err := json.Marshal(map[string]any{"id": "flashpin-operator", "jsonrpc": "2.0", "method": method, "params": params})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(c.User, c.Password)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("quobyte %s: %w", method, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("quobyte %s: HTTP %d", method, resp.StatusCode)
	}
	var envelope struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		return fmt.Errorf("quobyte %s: decode response: %w", method, err)
	}
	if envelope.Error != nil {
		return &Error{Method: method, Code: envelope.Error.Code, Message: envelope.Error.Message}
	}
	if out == nil || len(envelope.Result) == 0 || string(envelope.Result) == "null" {
		return nil
	}
	return json.Unmarshal(envelope.Result, out)
}

type label struct {
	EntityID   string `json:"entity_id"`
	EntityType string `json:"entity_type"`
	Name       string `json:"name"`
	Namespace  string `json:"namespace"`
	Value      string `json:"value"`
}

func volumeLabel(volumeID, key, value string) label {
	return label{EntityID: volumeID, EntityType: entityTypeVolume, Name: key, Namespace: labelNamespace, Value: value}
}

// SetPlacement applies the SSD placement label to a volume (warm intent).
func (c *Client) SetPlacement(ctx context.Context, volumeID, key, value string) error {
	return c.Call(ctx, "setLabels", map[string]any{"label": []label{volumeLabel(volumeID, key, value)}}, nil)
}

// RemovePlacement removes the SSD placement label (enables demotion).
func (c *Client) RemovePlacement(ctx context.Context, volumeID, key, value string) error {
	return c.Call(ctx, "deleteLabels", map[string]any{"label": []label{volumeLabel(volumeID, key, value)}}, nil)
}

// HasPlacement reports whether the volume still carries key=value.
func (c *Client) HasPlacement(ctx context.Context, volumeID, key, value string) (bool, error) {
	var res struct {
		Label  []label `json:"label"`
		Labels []label `json:"labels"`
	}
	err := c.Call(ctx, "getLabels", map[string]any{
		"filter_entity_id":   volumeID,
		"filter_entity_type": entityTypeVolume,
		"label_name":         key,
		"namespace":          labelNamespace,
	}, &res)
	if err != nil {
		return false, err
	}
	for _, l := range append(res.Label, res.Labels...) {
		if l.Name == key && l.Value == value {
			return true, nil
		}
	}
	return false, nil
}

// EnforcePlacement starts migrating the volume onto its placement devices and
// returns the task id.
func (c *Client) EnforcePlacement(ctx context.Context, volumeID string) (string, error) {
	var res struct {
		TaskID json.RawMessage `json:"task_id"`
	}
	err := c.Call(ctx, "createTask", map[string]any{
		"task_type":           enforcePlacementTask,
		"restrict_to_volumes": []string{volumeID},
		"task_priority":       "HIGH",
		"comment":             "flashpin-operator pre-warm",
	}, &res)
	if err != nil {
		return "", err
	}
	id := strings.Trim(string(res.TaskID), `"`)
	if id == "" || id == "null" {
		return "", fmt.Errorf("quobyte createTask for volume %s returned no task_id", volumeID)
	}
	return id, nil
}

// WarmStatus looks the task up by id.
func (c *Client) WarmStatus(ctx context.Context, taskID string) (*WarmStatus, error) {
	var res struct {
		Tasks []struct {
			State    string `json:"state"`
			Progress struct {
				SuccessFraction *float64 `json:"success_fraction"`
				FailureFraction float64  `json:"failure_fraction"`
				EtaS            *float64 `json:"eta_s"`
			} `json:"progress"`
		} `json:"tasks"`
	}
	if err := c.Call(ctx, "getTaskList", map[string]any{"task_id": []string{taskID}}, &res); err != nil {
		return nil, err
	}
	if len(res.Tasks) == 0 {
		return nil, nil
	}
	t := res.Tasks[0]
	ws := &WarmStatus{State: t.State}
	if t.Progress.SuccessFraction != nil {
		ws.Fraction = *t.Progress.SuccessFraction
	}
	if t.Progress.EtaS != nil {
		eta := int64(*t.Progress.EtaS)
		ws.EtaSeconds = &eta
	}
	st := strings.ToUpper(t.State)
	failed, ok := failureStates[st], successStates[st]
	ws.Finished = ok || failed || ws.Fraction >= 1.0
	ws.Succeeded = (ok || ws.Fraction >= 1.0) && !failed && t.Progress.FailureFraction == 0
	return ws, nil
}
