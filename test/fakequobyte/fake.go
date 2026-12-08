// Package fakequobyte is a tiny in-memory stand-in for the Quobyte JSON-RPC
// management API. It implements just enough (labels, ENFORCE_PLACEMENT tasks,
// tenants, volumes) for unit tests and the fast e2e mode. The real-Quobyte e2e
// job exercises the same suite against an actual cluster.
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

type task struct {
	volumes []string
	polls   int
}

// Server is an http.Handler. A task reports RUNNING for StepsToFinish polls
// (advancing its success_fraction), then FINISHED.
type Server struct {
	User, Password string
	StepsToFinish  int

	mu      sync.Mutex
	labels  map[string]label // key: entity_id/name
	tasks   map[string]*task
	tenants map[string]string // name -> id
	volumes map[string]string // name -> uuid
	seq     int
	Calls   []string
}

func New() *Server {
	return &Server{User: "admin", Password: "quobyte", StepsToFinish: 2,
		labels: map[string]label{}, tasks: map[string]*task{}, tenants: map[string]string{}, volumes: map[string]string{}}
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
	s.Calls = append(s.Calls, method)
	switch method {
	case "setLabels", "deleteLabels":
		var p struct {
			Label []label `json:"label"`
		}
		_ = json.Unmarshal(raw, &p)
		for _, l := range p.Label {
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
			Volumes []string `json:"restrict_to_volumes"`
		}
		_ = json.Unmarshal(raw, &p)
		id := fmt.Sprintf("%d", 1000+len(s.tasks))
		s.tasks[id] = &task{volumes: p.Volumes}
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
			state, frac := "RUNNING", float64(t.polls)/float64(s.StepsToFinish+1)
			if t.polls > s.StepsToFinish {
				state, frac = "FINISHED", 1.0
			}
			tasks = append(tasks, map[string]any{"task_id": id, "state": state,
				"progress": map[string]any{"success_fraction": frac, "failure_fraction": 0, "eta_s": 5}})
		}
		return map[string]any{"tasks": tasks}, nil
	case "setTenant":
		var p struct {
			Tenant struct {
				Name string `json:"name"`
			} `json:"tenant"`
		}
		_ = json.Unmarshal(raw, &p)
		id, ok := s.tenants[p.Tenant.Name]
		if !ok {
			id = s.nextID("10000000")
			s.tenants[p.Tenant.Name] = id
		}
		return map[string]any{"tenant_id": id}, nil
	case "resolveTenantName":
		var p struct {
			Name string `json:"tenant_name"`
		}
		_ = json.Unmarshal(raw, &p)
		id, ok := s.tenants[p.Name]
		if !ok {
			return nil, &rpcError{Code: -24, Message: "ENTITY_NOT_FOUND: Tenant " + p.Name + " does not exist"}
		}
		return map[string]any{"tenant_id": id, "tenant_name": p.Name}, nil
	case "createVolume":
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &p)
		if _, ok := s.volumes[p.Name]; ok {
			return nil, &rpcError{Code: -2, Message: "ENTITY_EXISTS_ALREADY"}
		}
		id := s.nextID("20000000")
		s.volumes[p.Name] = id
		return map[string]any{"volume_uuid": id}, nil
	}
	return nil, &rpcError{Code: -32601, Message: "method not found: " + method}
}
