// Package fakequobyte is an in-memory stand-in for the Quobyte JSON-RPC API, for unit tests and fast e2e.
package fakequobyte

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
)

type label struct {
	EntityID   string `json:"entity_id"`
	EntityType string `json:"entity_type"`
	Name       string `json:"name"`
	Namespace  string `json:"namespace"`
	Value      string `json:"value"`
}

// The single tenant a free Quobyte license allows.
const defaultTenant = "10000000-0000-0000-0000-000000000001"

type task struct {
	polls int
	fails bool
}

// Server reports a task as RUNNING for StepsToFinish polls, then FINISHED.
type Server struct {
	User, Password string
	StepsToFinish  int
	FailTasks      int // the next N tasks end FAILED

	mu      sync.Mutex
	labels  map[string]label // key: entity_id/name
	tasks   map[string]*task
	volumes map[string]string // name -> uuid
	seq     int
	calls   []string
	down    bool
}

func New() *Server {
	return &Server{User: "admin", Password: "quobyte", StepsToFinish: 2,
		labels: map[string]label{}, tasks: map[string]*task{}, volumes: map[string]string{}}
}

// Labels returns a copy of the labels on an entity (for assertions).
func (s *Server) Labels(entityID string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for _, l := range s.labels {
		if l.EntityID == entityID {
			out[l.Name] = l.Value
		}
	}
	return out
}

// SetDown makes every request fail with HTTP 503 (simulated outage).
func (s *Server) SetDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.down = down
}

// ForgetTasks drops all tasks, as Quobyte does when it garbage-collects them.
func (s *Server) ForgetTasks() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks = map[string]*task{}
}

// CallCount returns how often a JSON-RPC method was called.
func (s *Server) CallCount(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c == method {
			n++
		}
	}
	return n
}

// DropLabel simulates an out-of-band label removal (residency regression).
func (s *Server) DropLabel(entityID, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.labels, entityID+"/"+name)
}

func (s *Server) nextID(prefix string) string {
	s.seq++
	return fmt.Sprintf("%s-%08d-0000-4000-8000-%012d", prefix, s.seq, s.seq)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if u, p, ok := r.BasicAuth(); !ok || u != s.User || p != s.Password {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	down := s.down
	s.mu.Unlock()
	if down {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		ID     any             `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	result, rpcErr := s.dispatch(req.Method, req.Params)
	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if rpcErr != nil {
		resp["error"] = rpcErr
	} else {
		resp["result"] = result
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *Server) dispatch(method string, raw json.RawMessage) (any, *rpcError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, method)
	switch method {
	case "setLabels", "deleteLabels":
		var p struct {
			Label []label `json:"label"`
		}
		_ = json.Unmarshal(raw, &p)
		for _, l := range p.Label {
			if l.EntityType != "VOLUME" || l.Namespace != "SYSTEM" || l.EntityID == "" {
				return nil, &rpcError{Code: -3, Message: "INVALID_ARGUMENT: unsupported label " + l.Name}
			}
			if method == "setLabels" {
				s.labels[l.EntityID+"/"+l.Name] = l
			} else {
				delete(s.labels, l.EntityID+"/"+l.Name)
			}
		}
		return map[string]any{}, nil
	case "getLabels":
		var p struct {
			EntityID  string `json:"filter_entity_id"`
			LabelName string `json:"label_name"`
		}
		_ = json.Unmarshal(raw, &p)
		out := []label{}
		for _, l := range s.labels {
			if l.EntityID == p.EntityID && (p.LabelName == "" || p.LabelName == l.Name) {
				out = append(out, l)
			}
		}
		return map[string]any{"label": out}, nil
	case "createTask":
		var p struct {
			Type    string   `json:"task_type"`
			Volumes []string `json:"restrict_to_volumes"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.Type != "ENFORCE_PLACEMENT" || len(p.Volumes) != 1 {
			return nil, &rpcError{Code: -3, Message: "INVALID_ARGUMENT: want ENFORCE_PLACEMENT restricted to one volume"}
		}
		s.seq++
		id := fmt.Sprintf("%d", 1000+s.seq)
		s.tasks[id] = &task{fails: s.FailTasks > 0}
		if s.FailTasks > 0 {
			s.FailTasks--
		}
		return map[string]any{"task_id": id}, nil
	case "getTaskList":
		var p struct {
			TaskID []string `json:"task_id"`
		}
		_ = json.Unmarshal(raw, &p)
		tasks := []any{}
		for _, id := range p.TaskID {
			t, ok := s.tasks[id]
			if !ok {
				continue
			}
			t.polls++
			state, frac, failed := "RUNNING", float64(t.polls)/float64(s.StepsToFinish+1), 0.0
			if t.polls > s.StepsToFinish {
				state, frac = "FINISHED", 1.0
				if t.fails {
					state, frac, failed = "FAILED", 0.5, 0.5
				}
			}
			tasks = append(tasks, map[string]any{"task_id": id, "state": state,
				"progress": map[string]any{"success_fraction": frac, "failure_fraction": failed, "eta_s": 5}})
		}
		return map[string]any{"tasks": tasks}, nil
	case "getTenant":
		return map[string]any{"tenant": []any{map[string]any{"tenant_id": defaultTenant, "name": "My Tenant"}}}, nil
	case "createVolume":
		var p struct {
			Name   string `json:"name"`
			Tenant string `json:"tenant_domain"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.Tenant != defaultTenant {
			return nil, &rpcError{Code: -24, Message: "ENTITY_NOT_FOUND: Tenant '" + p.Tenant + "' does not exist"}
		}
		if _, ok := s.volumes[p.Name]; ok {
			return nil, &rpcError{Code: -2, Message: "ENTITY_EXISTS_ALREADY"}
		}
		id := s.nextID("20000000")
		s.volumes[p.Name] = id
		return map[string]any{"volume_uuid": id}, nil
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + method}
}
