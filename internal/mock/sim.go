package mock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ai-api/internal/aiapp"
	"ai-api/internal/tumblebug"
	"ai-api/internal/upstream"
)

// Sim adds the writes to a World so the Facade can be driven end to end in
// mock mode: a node group comes up after a few seconds, a deployment walks
// through AI-App's phases, a removal takes a moment. Nothing leaves the
// process. Speed scales every wait (1 = demo pace).
type Sim struct {
	W     *World
	Speed float64
	// SoldOut simulates CSP stock-outs for the retry path: "specId@zone"
	// fails in that zone (ZoneCapacity), "specId" in every zone of its
	// region (RegionCapacity). The failed node stays as Failed, as in
	// CB-Tumblebug.
	SoldOut map[string]bool

	mu       sync.Mutex
	requests map[string]map[string]any // deployment ID -> request as sent, env included
	ipSeq    atomic.Int32
}

func NewSim(w *World, speed float64) *Sim {
	return &Sim{W: w, Speed: speed, requests: map[string]map[string]any{}}
}

// Infra is the CB-Tumblebug side: the World's reads plus the writes.
func (s *Sim) Infra() InfraSim { return InfraSim{tbView{s.W}, s} }

// App is the AI-App side: the World's reads plus the writes.
func (s *Sim) App() AppSim { return AppSim{aiView{s.W}, s} }

type InfraSim struct {
	tbView
	s *Sim
}

type AppSim struct {
	aiView
	s *Sim
}

func (s *Sim) wait(sec float64) {
	if s.Speed > 0 {
		time.Sleep(time.Duration(sec * s.Speed * float64(time.Second)))
	}
}

func (s *Sim) nextIP() string { return fmt.Sprintf("198.51.100.%d", 100+s.ipSeq.Add(1)) }

func rejected(service string, status int, msg string) error {
	return &upstream.Error{Service: service, Operation: "mock", Status: status, Err: fmt.Errorf("%s", msg), Message: msg}
}

func randHex(n int) string {
	b := make([]byte, n/2)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- infra ----

func (v InfraSim) Node(_ context.Context, _, infra, node string) (tumblebug.Node, error) {
	n, ok := v.s.W.Node(infra, node)
	if !ok {
		return tumblebug.Node{}, tumblebug.ErrNotFound
	}
	return n, nil
}

func (v InfraSim) ReviewNodeGroup(_ context.Context, _, _ string, r tumblebug.NodeGroupReq) (tumblebug.NodeGroupReview, error) {
	sp, ok := v.s.W.SpecFor(r.SpecID)
	if !ok {
		return tumblebug.NodeGroupReview{CanCreate: false, Status: "Error", Errors: []string{"spec not found: " + r.SpecID}}, nil
	}
	return tumblebug.NodeGroupReview{CanCreate: true, Status: "Ready", EstimatedCost: fmt.Sprintf("$%.4f/hour", sp.CostPerHour)}, nil
}

// AddNodeGroup answers once the node runs, as CB-Tumblebug does.
func (v InfraSim) AddNodeGroup(_ context.Context, _, infra string, r tumblebug.NodeGroupReq) error {
	sp, ok := v.s.W.SpecFor(r.SpecID)
	if !ok {
		return rejected("tumblebug", 400, "spec not found: "+r.SpecID)
	}
	id := r.Name + "-1"
	if _, dup := v.s.W.Node(infra, id); dup {
		return rejected("tumblebug", 409, "node already exists: "+id)
	}
	zone := r.Zone
	if zone == "" && len(sp.AvailableZones) > 0 {
		zone = sp.AvailableZones[0] // CB-Tumblebug places it in a zone that offers the spec
	}
	n := tumblebug.Node{ID: id, Name: id, InfraID: infra, NodeGroupID: r.Name, Status: "Creating", TargetStatus: "Running", TargetAction: "Create",
		CreatedTime: time.Now().UTC().Format("2006-01-02 15:04:05"), SpecID: r.SpecID, ImageID: r.ImageID, CSPSpecName: sp.CSPSpecName,
		ConnectionName: sp.ProviderName + "-" + sp.RegionName, Region: tumblebug.NodeRegion{Region: sp.RegionName, Zone: zone},
		Label: r.Label, Description: r.Description, Image: tumblebug.NodeImage{OSType: "Ubuntu 24.04"}, SSHPort: 22}
	v.s.W.AddNode(n, tumblebug.Spec{})
	v.s.wait(2)
	if class := v.s.soldOut(r.SpecID, zone); class != "" {
		msg := fmt.Sprintf("simulated stock-out: %s in %s", sp.CSPSpecName, firstNonEmpty(zone, sp.RegionName))
		v.s.W.SetNodeFailed(infra, id, msg, &tumblebug.ProvisioningFailure{Class: class, Retryable: true, AttemptedZone: zone,
			CSPErrorCode: "InsufficientInstanceCapacity", Message: msg})
		return rejected("tumblebug", 500, "VM "+id+": "+msg)
	}
	v.s.wait(2)
	v.s.W.SetNodeRunning(infra, id, v.s.nextIP())
	return nil
}

func (s *Sim) soldOut(specID, zone string) string {
	switch {
	case s.SoldOut[specID]:
		return tumblebug.FailureRegionCapacity
	case zone != "" && s.SoldOut[specID+"@"+zone]:
		return tumblebug.FailureZoneCapacity
	}
	return ""
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (v InfraSim) ControlNode(_ context.Context, _, infra, node, action string) error {
	if _, ok := v.s.W.Node(infra, node); !ok {
		return tumblebug.ErrNotFound
	}
	switch action {
	case "suspend":
		v.s.W.SetNodeStatus(infra, node, "Suspending")
		go func() { v.s.wait(2); v.s.W.SetNodeStatus(infra, node, "Suspended") }()
	case "resume", "reboot":
		v.s.W.SetNodeStatus(infra, node, "Resuming")
		go func() { v.s.wait(2.5); v.s.W.SetNodeRunning(infra, node, "") }()
	case "terminate":
		// Like CB-Tumblebug: the record stays as Terminated until deleted.
		v.s.W.SetNodeStatus(infra, node, "Terminating")
		go func() { v.s.wait(2); v.s.W.SetNodeStatus(infra, node, "Terminated") }()
	default:
		return rejected("tumblebug", 400, "unknown action: "+action)
	}
	return nil
}

func (v InfraSim) DeleteNode(_ context.Context, _, infra, node string) error {
	if _, ok := v.s.W.Node(infra, node); !ok {
		return tumblebug.ErrNotFound
	}
	v.s.W.RemoveNode(infra, node)
	return nil
}

func (v InfraSim) DeleteFailedNode(ctx context.Context, ns, infra, node string) error {
	return v.DeleteNode(ctx, ns, infra, node)
}

// DeleteNodeGroupSecurityGroup: the mock keeps no security groups.
func (v InfraSim) DeleteNodeGroupSecurityGroup(context.Context, string, string, string) error {
	return nil
}

// ---- app ----

// CreateDeployment takes an aiapp.NewDeployment or a request map read back
// with DeploymentRequest, records it and runs it in the background.
func (v AppSim) CreateDeployment(_ context.Context, body any) (aiapp.Deployment, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return aiapp.Deployment{}, err
	}
	var req aiapp.NewDeployment
	var asMap map[string]any
	if json.Unmarshal(raw, &req) != nil || json.Unmarshal(raw, &asMap) != nil || len(req.Targets) == 0 {
		return aiapp.Deployment{}, rejected("ai-app", 400, "type, targets are required")
	}
	t := req.Targets[0]
	n, ok := v.s.W.Node(t.InfraID, t.NodeID)
	if !ok {
		return aiapp.Deployment{}, rejected("ai-app", 404, "node not found: "+t.InfraID+"/"+t.NodeID)
	}
	var workKey string
	switch {
	case req.Type == "inference" && req.Inference != nil:
		m, err := v.Model(context.Background(), req.Inference.ModelID)
		if err != nil {
			return aiapp.Deployment{}, rejected("ai-app", 404, "model not found: "+req.Inference.ModelID)
		}
		if !artifactRuns(m, req.Inference.ArtifactID, req.Inference.RuntimeID) {
			return aiapp.Deployment{}, rejected("ai-app", 422, fmt.Sprintf("artifact %s does not run on %s", req.Inference.ArtifactID, req.Inference.RuntimeID))
		}
		workKey = "ms-" + req.Inference.RuntimeID
	case req.Type == "app" && req.App != nil:
		if _, _, ok := v.s.W.AppPorts(req.App.Name, req.App.Version); !ok {
			return aiapp.Deployment{}, rejected("ai-app", 404, "app not found: "+req.App.Name)
		}
		if req.App.Name == "langflow" && req.App.Env["LANGFLOW_SUPERUSER_PASSWORD"] == "" {
			return aiapp.Deployment{}, rejected("ai-app", 400, "LANGFLOW_SUPERUSER_PASSWORD is not set: give it in the deployment env")
		}
		workKey = "app-" + req.App.Name
	default:
		return aiapp.Deployment{}, rejected("ai-app", 400, "type must be inference or app with its body")
	}
	id := strings.Join([]string{randHex(8), randHex(4), randHex(4), randHex(4), randHex(12)}, "-")
	d := aiapp.Deployment{ID: id, Type: req.Type, Status: "pending", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Request: aiapp.DeploymentRequest{Type: req.Type, Targets: req.Targets},
		Nodes:   []aiapp.DeploymentNode{{Target: t, Status: "pending", Phase: "reading-node"}}}
	if req.Inference != nil {
		d.Request.Inference = &aiapp.InferenceReq{ModelID: req.Inference.ModelID, ArtifactID: req.Inference.ArtifactID, RuntimeID: req.Inference.RuntimeID, GPU: req.Inference.GPU}
	}
	if req.App != nil {
		d.Request.App = &aiapp.AppReq{Name: req.App.Name, Version: req.App.Version}
	}
	v.s.mu.Lock()
	v.s.requests[id] = asMap
	v.s.mu.Unlock()
	v.s.W.AddDeployment(d)
	v.s.W.SetDeployment(id, "deploying", "reading-node", "", 0)
	go v.s.run(id, req, n, workKey)
	return d, nil
}

func artifactRuns(m aiapp.Model, artifactID, runtimeID string) bool {
	for _, a := range m.Artifacts {
		if a.ID != artifactID {
			continue
		}
		for _, r := range a.Runtimes {
			if r.RuntimeID == runtimeID {
				return true
			}
		}
	}
	return false
}

type phase struct {
	name, task string
	secs       float64
	done       int
}

// run walks the phases AI-App reports (ETRI env test 2026-11-18) and puts
// the endpoint up at the end.
func (s *Sim) run(id string, req aiapp.NewDeployment, n tumblebug.Node, workKey string) {
	var phases []phase
	if req.Type == "inference" {
		phases = []phase{{"reading-node", "", 0.5, 0}, {"checking-ssh", "", 0.5, 0},
			{"install-gpu-driver", "Read the vendors of the display controllers", 1, 0},
			{"install-docker", "Install the NVIDIA Container Toolkit", 1.5, 0},
			{"compose-up", "Start the project, replacing what the previous deployment left", 1.5, 1},
			{"compose-up", "Wait until the service answers", 3, 1}, {"opening-ports", "", 0.5, 2}}
	} else {
		phases = []phase{{"reading-node", "", 0.5, 0}, {"staging", "", 0.5, 0}, {"install-docker", "", 1, 0},
			{"copy-and-run", "Run the script", 1.5, 1}, {"copy-and-run", "Wait until the application ports answer", 2, 1},
			{"opening-ports", "", 0.5, 2}}
	}
	for _, p := range phases {
		s.W.SetDeployment(id, "deploying", p.name, p.task, p.done)
		s.wait(p.secs)
	}
	s.W.SetDeployment(id, "running", "done", "", 2)
	cur, _ := s.W.Node(n.InfraID, n.ID)
	t := req.Targets[0]
	ep := aiapp.Endpoint{NsID: t.NsID, InfraID: n.InfraID, NodeID: n.ID, Type: req.Type, WorkKey: workKey, DeploymentID: id,
		DeployedAt: time.Now().UTC().Format(time.RFC3339Nano), NodeStatus: cur.Status, Available: true, Host: cur.PublicIP, PortsOpened: true}
	if req.Type == "inference" {
		port := s.W.RuntimePort(req.Inference.RuntimeID)
		ep.RuntimeID, ep.ModelID, ep.ArtifactID = req.Inference.RuntimeID, req.Inference.ModelID, req.Inference.ArtifactID
		ep.URL, ep.Ports = fmt.Sprintf("http://%s:%d/v1", cur.PublicIP, port), []int{port}
		if req.Inference.RuntimeID == "vllm" {
			// Like AI-App: the same node keeps its vLLM key across deployments.
			ep.APIKey = s.keyFor(n.InfraID, n.ID)
			ep.HealthURL = fmt.Sprintf("http://%s:%d/health", cur.PublicIP, port)
		}
	} else {
		ports, ver, _ := s.W.AppPorts(req.App.Name, req.App.Version)
		ep.Name, ep.Version, ep.Ports = req.App.Name, ver, ports
		for _, p := range ports {
			ep.URLs = append(ep.URLs, aiapp.EndpointURL{Port: p, URL: fmt.Sprintf("http://%s:%d", cur.PublicIP, p)})
		}
	}
	s.W.UpsertEndpoint(ep)
}

func (s *Sim) keyFor(infra, node string) string {
	for _, e := range s.W.endpointsSnapshot() {
		if e.InfraID == infra && e.NodeID == node && e.Type == "inference" && e.APIKey != "" && !strings.HasPrefix(e.APIKey, "****") {
			return e.APIKey
		}
	}
	return randHex(32)
}

func (v AppSim) DeleteDeployment(_ context.Context, id string) error {
	d, err := v.Deployment(context.Background(), id)
	if err != nil {
		return err
	}
	if inProgress(d.Status) {
		return rejected("ai-app", 409, "deployment is still "+d.Status)
	}
	if d.Status == "removed" || len(d.Nodes) == 0 {
		return nil
	}
	workKey := "app-"
	if d.Request.Inference != nil {
		workKey = "ms-" + d.Request.Inference.RuntimeID
	} else if d.Request.App != nil {
		workKey += d.Request.App.Name
	}
	t := d.Nodes[0].Target
	v.s.W.SetDeployment(id, "removing", "compose-down", "", 0)
	go func() {
		v.s.wait(1.5)
		v.s.W.SetDeployment(id, "removed", "done", "", 1)
		v.s.W.RemoveEndpoint(t.InfraID, t.NodeID, workKey)
	}()
	return nil
}

// DeploymentRequest returns the request as sent. Deployments loaded from the
// fixtures were never sent here; their request is rebuilt from the record
// (without env, which the saved responses do not carry).
func (v AppSim) DeploymentRequest(_ context.Context, id string) (map[string]any, error) {
	v.s.mu.Lock()
	req, ok := v.s.requests[id]
	v.s.mu.Unlock()
	if !ok {
		d, err := v.Deployment(context.Background(), id)
		if err != nil {
			return nil, err
		}
		b, _ := json.Marshal(d.Request)
		_ = json.Unmarshal(b, &req)
	}
	b, _ := json.Marshal(req)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out, nil
}
