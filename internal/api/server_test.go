package api_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"ai-api/internal/api"
	"ai-api/internal/fixtures"
	"ai-api/internal/mock"
	"ai-api/internal/tumblebug"
)

type env struct {
	Data  json.RawMessage `json:"data"`
	Meta  map[string]any  `json:"meta"`
	Error *api.APIError   `json:"error"`
}

func newServer(t *testing.T, actions bool) (*httptest.Server, *mock.Sim) {
	t.Helper()
	w, err := mock.Load(fixtures.FS(), "gpu-vm")
	if err != nil {
		t.Fatal(err)
	}
	sim := mock.NewSim(w, 0.001)
	srv := &api.Server{Infra: sim.Infra(), App: sim.App(), NS: "gpu-vm", Mode: "mock", Actions: actions,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s := httptest.NewServer(srv.Handler())
	t.Cleanup(s.Close)
	return s, sim
}

func call(t *testing.T, s *httptest.Server, method, path, body string, out any) (int, env, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, s.URL+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var e env
	if err := json.NewDecoder(resp.Body).Decode(&e); err != nil {
		t.Fatalf("%s %s: not an envelope: %v", method, path, err)
	}
	if e.Meta["traceId"] == "" || resp.Header.Get("X-Trace-Id") == "" {
		t.Errorf("%s %s: missing traceId", method, path)
	}
	if out != nil && e.Data != nil {
		if err := json.Unmarshal(e.Data, out); err != nil {
			t.Fatalf("%s %s: data: %v", method, path, err)
		}
	}
	return resp.StatusCode, e, resp.Header
}

func TestReads(t *testing.T) {
	s, _ := newServer(t, true)
	var st struct {
		Mode    string `json:"mode"`
		Actions bool   `json:"actions"`
	}
	if code, _, _ := call(t, s, "GET", "/v1/status", "", &st); code != 200 || st.Mode != "mock" || !st.Actions {
		t.Errorf("status: %d %+v", code, st)
	}
	var nodes []map[string]any
	if code, e, _ := call(t, s, "GET", "/v1/infra/nodes", "", &nodes); code != 200 || len(nodes) != 3 || e.Meta["total"] != float64(3) {
		t.Errorf("nodes: %d %d %v", code, len(nodes), e.Meta)
	}
	if code, _, _ := call(t, s, "GET", "/v1/infra/infras/gpu-vm/nodes/aws-2", "", nil); code != 200 {
		t.Errorf("node: %d", code)
	}
	if code, e, _ := call(t, s, "GET", "/v1/infra/infras/gpu-vm/nodes/nope", "", nil); code != 404 || e.Error.Code != "NOT_FOUND" {
		t.Errorf("missing node: %d %+v", code, e.Error)
	}
	if code, _, _ := call(t, s, "GET", "/v1/infra/specs/aws+us-east-1+g6.2xlarge", "", nil); code != 200 {
		t.Errorf("spec: %d", code)
	}
	var models []struct {
		ID string `json:"id"`
	}
	// A page of 2 holds the seeds qwen3-*; the search must look past it.
	if code, e, _ := call(t, s, "GET", "/v1/app/models?q=ministral&limit=2", "", &models); code != 200 || len(models) != 1 || e.Meta["total"] != float64(1) {
		t.Errorf("search: %d %v %v", code, models, e.Meta)
	}
	if _, _, _ = call(t, s, "GET", "/v1/app/models?runtimeId=ollama&limit=1000", "", &models); len(models) != 1 || models[0].ID != "qwen3-vl-8b" {
		t.Errorf("runtime filter: %v", models)
	}
	resp, _ := http.Get(s.URL + "/v1/app/deployments")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(b), `"env"`) || strings.Contains(string(b), `"compose"`) {
		t.Error("deployment records must not carry env or compose")
	}
	if code, e, _ := call(t, s, "GET", "/v1/nope", "", nil); code != 404 || e.Error == nil {
		t.Errorf("unknown path: %d", code)
	}
}

func TestWritesOff(t *testing.T) {
	s, _ := newServer(t, false)
	for _, c := range [][2]string{
		{"POST", "/v1/infra/infras/gpu-vm/node-groups"},
		{"POST", "/v1/infra/infras/gpu-vm/nodes/aws-2/suspend"},
		{"POST", "/v1/app/deployments"},
		{"DELETE", "/v1/app/deployments/x"},
		{"DELETE", "/v1/infra/infras/gpu-vm/nodes/aws-2"},
	} {
		if code, e, _ := call(t, s, c[0], c[1], "{}", nil); code != 501 || e.Error.Code != "NOT_ENABLED" {
			t.Errorf("%s %s with actions off: %d %+v", c[0], c[1], code, e.Error)
		}
	}
}

// waitDone polls a deployment's progress until AI-App would say done.
func waitDone(t *testing.T, s *httptest.Server, id string) string {
	t.Helper()
	for i := 0; i < 500; i++ {
		var p struct {
			Done   bool   `json:"done"`
			Status string `json:"status"`
		}
		call(t, s, "GET", "/v1/app/deployments/"+id+"/progress", "", &p)
		if p.Done {
			return p.Status
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("deployment %s did not finish", id)
	return ""
}

func TestCreateDeployRedeployRemove(t *testing.T) {
	s, sim := newServer(t, true)
	group := `{"name":"svc-a","specId":"gcp+us-central1+g2-standard-8","imageId":"img","label":{"managed-by":"ai-mcmp-portal"}}`
	var rv struct {
		CanCreate bool `json:"canCreate"`
	}
	if code, _, _ := call(t, s, "POST", "/v1/infra/infras/gpu-vm/node-groups/review", group, &rv); code != 200 || !rv.CanCreate {
		t.Fatalf("review: %d %+v", code, rv)
	}
	if code, e, _ := call(t, s, "POST", "/v1/infra/infras/gpu-vm/node-groups", group, nil); code != 201 {
		t.Fatalf("add node group: %d %+v", code, e.Error)
	}
	var node struct {
		Status   string `json:"status"`
		PublicIP string `json:"publicIP"`
	}
	call(t, s, "GET", "/v1/infra/infras/gpu-vm/nodes/svc-a-1", "", &node)
	if node.Status != "Running" || node.PublicIP == "" {
		t.Fatalf("new node: %+v", node)
	}

	target := `"targets":[{"kind":"node","nsId":"gpu-vm","infraId":"gpu-vm","nodeId":"svc-a-1"}]`
	var dep struct {
		ID string `json:"id"`
	}
	if code, e, _ := call(t, s, "POST", "/v1/app/deployments", `{"type":"inference",`+target+`,"inference":{"modelId":"ministral-3-8b","artifactId":"hf-fp8","runtimeId":"vllm"}}`, &dep); code != 202 {
		t.Fatalf("inference: %d %+v", code, e.Error)
	}
	if st := waitDone(t, s, dep.ID); st != "running" {
		t.Fatalf("inference ended %s", st)
	}
	if code, e, _ := call(t, s, "POST", "/v1/app/deployments", `{"type":"inference",`+target+`,"inference":{"modelId":"qwen3-vl-8b","artifactId":"ollama-gguf","runtimeId":"vllm"}}`, nil); code != 422 || e.Error.Code != "UPSTREAM_REJECTED" {
		t.Errorf("an artifact the runtime cannot run: %d %+v", code, e.Error)
	}

	// The list masks the key; the key route gives it whole, no-store.
	var eps []struct {
		NodeID string `json:"nodeId"`
		APIKey string `json:"apiKey"`
	}
	call(t, s, "GET", "/v1/app/endpoints", "", &eps)
	for _, e := range eps {
		if e.NodeID == "svc-a-1" && !strings.HasPrefix(e.APIKey, "****") {
			t.Errorf("endpoint list leaks the key: %q", e.APIKey)
		}
	}
	var key struct {
		APIKey string `json:"apiKey"`
	}
	code, _, hdr := call(t, s, "POST", "/v1/app/endpoints/api-key", `{"infraId":"gpu-vm","nodeId":"svc-a-1"}`, &key)
	if code != 200 || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(key.APIKey) || hdr.Get("Cache-Control") != "no-store" {
		t.Errorf("api-key: %d %q %q", code, key.APIKey, hdr.Get("Cache-Control"))
	}

	if code, e, _ := call(t, s, "POST", "/v1/app/deployments", `{"type":"app",`+target+`,"app":{"name":"langflow"}}`, nil); code != 400 || !strings.Contains(e.Error.Message, "LANGFLOW_SUPERUSER_PASSWORD") {
		t.Errorf("langflow without a password should carry AI-App's message: %d %+v", code, e.Error)
	}
	var app struct {
		ID string `json:"id"`
	}
	call(t, s, "POST", "/v1/app/deployments", `{"type":"app",`+target+`,"app":{"name":"langflow","env":{"LANGFLOW_SUPERUSER_PASSWORD":"pw-1","MODEL_BASE_URL":"http://old/v1"}}}`, &app)
	if st := waitDone(t, s, app.ID); st != "running" {
		t.Fatalf("app ended %s", st)
	}

	// Redeploy with a new address: the password stays inside AI-API.
	var again struct {
		ID string `json:"id"`
	}
	if code, e, _ := call(t, s, "POST", "/v1/app/deployments/"+app.ID+"/redeploy", `{"env":{"MODEL_BASE_URL":"http://new/v1"}}`, &again); code != 202 {
		t.Fatalf("redeploy: %d %+v", code, e.Error)
	}
	waitDone(t, s, again.ID)
	req, _ := sim.App().DeploymentRequest(t.Context(), again.ID)
	envv := req["app"].(map[string]any)["env"].(map[string]any)
	if envv["MODEL_BASE_URL"] != "http://new/v1" || envv["LANGFLOW_SUPERUSER_PASSWORD"] != "pw-1" {
		t.Errorf("redeployed env: %v", envv)
	}

	if code, _, _ := call(t, s, "DELETE", "/v1/app/deployments/"+again.ID, "", nil); code != 202 {
		t.Fatalf("remove: %d", code)
	}
	if st := waitDone(t, s, again.ID); st != "removed" {
		t.Errorf("removal ended %s", st)
	}
	if code, _, _ := call(t, s, "POST", "/v1/infra/infras/gpu-vm/nodes/svc-a-1/suspend", "", nil); code != 202 {
		t.Errorf("suspend: %d", code)
	}
	if code, _, _ := call(t, s, "POST", "/v1/infra/infras/gpu-vm/nodes/svc-a-1/explode", "", nil); code != 400 {
		t.Errorf("unknown action: %d", code)
	}
	if code, _, _ := call(t, s, "POST", "/v1/infra/infras/gpu-vm/nodes/svc-a-1/terminate", "", nil); code != 202 {
		t.Errorf("terminate: %d", code)
	}
	for i := 0; i < 500 && node.Status != "Terminated"; i++ {
		call(t, s, "GET", "/v1/infra/infras/gpu-vm/nodes/svc-a-1", "", &node)
		time.Sleep(2 * time.Millisecond)
	}
	if node.Status != "Terminated" {
		t.Fatalf("terminated node should stay as Terminated until deleted: %+v", node)
	}
	if code, _, _ := call(t, s, "DELETE", "/v1/infra/infras/gpu-vm/nodes/svc-a-1", "", nil); code != 200 {
		t.Errorf("delete node: %d", code)
	}
	if code, _, _ := call(t, s, "GET", "/v1/infra/infras/gpu-vm/nodes/svc-a-1", "", nil); code != 404 {
		t.Errorf("deleted node should be gone: %d", code)
	}
}

// A stock-out leaves a Failed node with its failure class; force removes only
// such a record, never a running node's.
func TestStockOutAndFailedNodeDelete(t *testing.T) {
	s, sim := newServer(t, true)
	sim.SoldOut = map[string]bool{"aws+us-east-1+g6.2xlarge@us-east-1a": true}
	body := `{"name":"svc-x","specId":"aws+us-east-1+g6.2xlarge","imageId":"ami-04d7347cf1033bb39","label":{"managed-by":"ai-mcmp-portal"}}`
	if code, e, _ := call(t, s, "POST", "/v1/infra/infras/gpu-vm/node-groups", body, nil); code < 500 || e.Error == nil {
		t.Fatalf("a stock-out should fail the add: %d %+v", code, e.Error)
	}
	var n tumblebug.Node
	if code, _, _ := call(t, s, "GET", "/v1/infra/infras/gpu-vm/nodes/svc-x-1", "", &n); code != 200 {
		t.Fatalf("failed node should stay readable: %d", code)
	}
	if n.Status != "Failed" || n.Failure == nil || n.Failure.Class != tumblebug.FailureZoneCapacity || n.Failure.AttemptedZone != "us-east-1a" || n.Region.Zone != "us-east-1a" {
		t.Fatalf("failed node: %+v %+v", n, n.Failure)
	}
	if code, e, _ := call(t, s, "DELETE", "/v1/infra/infras/gpu-vm/nodes/aws-2?force=true", "", nil); code != 409 || e.Error.Code != "CONFLICT" {
		t.Fatalf("force on a running node must be refused: %d %+v", code, e.Error)
	}
	sg := "/v1/infra/infras/gpu-vm/node-groups/svc-x/security-group"
	if code, e, _ := call(t, s, "DELETE", sg, "", nil); code != 409 || e.Error.Code != "CONFLICT" {
		t.Fatalf("the security group of a group with a node left must stay: %d %+v", code, e.Error)
	}
	if code, _, _ := call(t, s, "DELETE", "/v1/infra/infras/gpu-vm/nodes/svc-x-1?force=true", "", nil); code != 200 {
		t.Fatalf("force delete of a failed node: %d", code)
	}
	if code, e, _ := call(t, s, "DELETE", sg, "", nil); code != 200 {
		t.Fatalf("security group of an empty group: %d %+v", code, e.Error)
	}
	if code, _, _ := call(t, s, "GET", "/v1/infra/infras/gpu-vm/nodes/svc-x-1", "", nil); code != 404 {
		t.Fatalf("record should be gone: %d", code)
	}
	// Another zone of the same spec has stock.
	body = `{"name":"svc-x-r2","specId":"aws+us-east-1+g6.2xlarge","imageId":"ami-04d7347cf1033bb39","zone":"us-east-1b"}`
	if code, e, _ := call(t, s, "POST", "/v1/infra/infras/gpu-vm/node-groups", body, nil); code != 201 {
		t.Fatalf("add in another zone: %d %+v", code, e.Error)
	}
	call(t, s, "GET", "/v1/infra/infras/gpu-vm/nodes/svc-x-r2-1", "", &n)
	if n.Status != "Running" || n.Region.Zone != "us-east-1b" {
		t.Fatalf("node in the other zone: %+v", n)
	}
}
