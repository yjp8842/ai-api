package aiapp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ai-api/internal/aiapp"
	"ai-api/internal/upstream"
)

func TestWriteCalls(t *testing.T) {
	var seen []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		seen = append(seen, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/aiapp/deployments":
			var d aiapp.NewDeployment
			_ = json.NewDecoder(r.Body).Decode(&d)
			if d.Type == "app" && d.App.Env["OLLAMA_BASE_URL"] == "" {
				w.WriteHeader(400)
				_, _ = w.Write([]byte(`{"message":"app.env: OLLAMA_BASE_URL is required"}`))
				return
			}
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"id":"d-1","type":"inference","status":"pending"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/aiapp/deployments/d-1":
			w.WriteHeader(202)
			_, _ = w.Write([]byte(`{"id":"d-1","status":"removing"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/aiapp/deployments/d-1":
			_, _ = w.Write([]byte(`{"id":"d-1","request":{"type":"app","app":{"name":"langflow","env":{"LANGFLOW_SUPERUSER_PASSWORD":"pw"}}}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	c := aiapp.NewClient(s.URL+"/aiapp", "tok", 5*time.Second)
	ctx := context.Background()

	gpu := true
	d, err := c.CreateDeployment(ctx, aiapp.NewDeployment{Type: "inference",
		Targets:   []aiapp.Target{{Kind: "node", NsID: "gpu-vm", InfraID: "gpu-vm", NodeID: "svc-a-1"}},
		Inference: &aiapp.NewInference{ModelID: "qwen3-vl-8b", ArtifactID: "ollama-gguf", RuntimeID: "ollama", GPU: &gpu}})
	if err != nil || d.ID != "d-1" || d.Status != "pending" {
		t.Fatalf("create: %+v %v", d, err)
	}
	_, err = c.CreateDeployment(ctx, aiapp.NewDeployment{Type: "app", App: &aiapp.NewApp{Name: "open-webui"}})
	var ue *upstream.Error
	if !errors.As(err, &ue) || ue.Status != 400 || upstream.MessageOf(err) != "app.env: OLLAMA_BASE_URL is required" {
		t.Errorf("a refused deployment should carry AI-App's message: %v", err)
	}
	if err := c.DeleteDeployment(ctx, "d-1"); err != nil {
		t.Fatal(err)
	}
	req, err := c.DeploymentRequest(ctx, "d-1")
	if err != nil || req["app"].(map[string]any)["env"].(map[string]any)["LANGFLOW_SUPERUSER_PASSWORD"] != "pw" {
		t.Errorf("request read back for a restart: %v %v", req, err)
	}
	if len(seen) != 4 || seen[0] != "POST /aiapp/deployments" || seen[2] != "DELETE /aiapp/deployments/d-1" {
		t.Errorf("calls: %v", seen)
	}
}
