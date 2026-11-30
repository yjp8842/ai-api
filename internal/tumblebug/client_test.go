package tumblebug_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ai-api/internal/tumblebug"
	"ai-api/internal/upstream"
)

// The read calls send GET only; the write calls are tested in TestWriteCalls.
func TestClientGETOnlyAndErrors(t *testing.T) {
	seenIDs := map[string]bool{} // CB-Tumblebug refuses a repeated x-request-id
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("client sent %s, only GET is allowed", r.Method)
		}
		if u, p, ok := r.BasicAuth(); !ok || u != "user" || p != "pw" {
			w.WriteHeader(401)
			return
		}
		rid := r.Header.Get("x-request-id")
		if !strings.HasPrefix(rid, "trace-1-") || seenIDs[rid] {
			t.Errorf("each call needs its own x-request-id under the trace, got %q", rid)
		}
		seenIDs[rid] = true
		switch r.URL.Path {
		case "/tumblebug/ns/gpu-vm/resources/node":
			_, _ = w.Write([]byte(`{"node":[{"id":"aws-2","infraId":"gpu-vm","status":"Running"}]}`))
		case "/tumblebug/ns/system/resources/spec/missing":
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"message":"no Node found"}`))
		default:
			w.WriteHeader(503)
		}
	}))
	defer s.Close()
	ctx := upstream.WithTraceID(context.Background(), "trace-1")

	c := tumblebug.NewClient(s.URL+"/tumblebug", "user", "pw", 5*time.Second)
	nodes, err := c.Nodes(ctx, "gpu-vm")
	if err != nil || len(nodes) != 1 || nodes[0].ID != "aws-2" {
		t.Fatalf("nodes: %v %+v", err, nodes)
	}
	if _, err := c.Spec(ctx, "missing"); !errors.Is(err, tumblebug.ErrNotFound) {
		t.Errorf("500 no Node found should be ErrNotFound, got %v", err)
	}
	var up *upstream.Error
	if _, err := c.Readyz(ctx); !errors.As(err, &up) || up.Status != 503 {
		t.Errorf("503 should be an upstream error, got %v", err)
	}
	bad := tumblebug.NewClient(s.URL+"/tumblebug", "user", "wrong", 5*time.Second)
	if _, err := bad.Readyz(ctx); !errors.As(err, &up) || up.Status != 401 {
		t.Errorf("401 should be an upstream error, got %v", err)
	}
}

func TestWriteCalls(t *testing.T) {
	var seen []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "user" || p != "pw" {
			w.WriteHeader(401)
			return
		}
		seen = append(seen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		switch r.URL.Path {
		case "/tb/ns/gpu-vm/infra/gpu-vm/nodeGroupDynamicReview":
			var req tumblebug.NodeGroupReq
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Name != "svc-a" || req.ImageID != "ami-1" || req.NodeGroupSize != 1 || req.Label["managed-by"] != "ai-mcmp-portal" || req.Zone != "us-east-1b" {
				t.Errorf("review body: %+v", req)
			}
			_, _ = w.Write([]byte(`{"canCreate":true,"status":"Ready","estimatedCost":"$0.98/hour"}`))
		case "/tb/ns/gpu-vm/infra/gpu-vm/nodeGroupDynamic":
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"message":"image not found in region"}`))
		case "/tb/ns/gpu-vm/control/infra/gpu-vm/node/svc-a-1":
			_, _ = w.Write([]byte(`{"message":"suspended"}`))
		case "/tb/ns/gpu-vm/infra/gpu-vm/node/svc-a-1", "/tb/ns/gpu-vm/resources/securityGroup/gpu-vm-svc-a":
			_, _ = w.Write([]byte(`{"message":"deleted"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	c := tumblebug.NewClient(s.URL+"/tb", "user", "pw", 5*time.Second)
	ctx := context.Background()
	req := tumblebug.NodeGroupReq{Name: "svc-a", SpecID: "aws+us-east-1+g6.2xlarge", ImageID: "ami-1", NodeGroupSize: 1, Label: map[string]string{"managed-by": "ai-mcmp-portal"}, Zone: "us-east-1b"}

	rv, err := c.ReviewNodeGroup(ctx, "gpu-vm", "gpu-vm", req)
	if err != nil || !rv.CanCreate || rv.EstimatedCost == "" {
		t.Fatalf("review: %+v %v", rv, err)
	}
	err = c.AddNodeGroup(ctx, "gpu-vm", "gpu-vm", req)
	var ue *upstream.Error
	if !errors.As(err, &ue) || ue.Status != 400 || ue.Message != "image not found in region" || upstream.MessageOf(err) != "image not found in region" {
		t.Errorf("a refused write should carry the upstream message: %v", err)
	}
	if err := c.ControlNode(ctx, "gpu-vm", "gpu-vm", "svc-a-1", "suspend"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteNode(ctx, "gpu-vm", "gpu-vm", "svc-a-1"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFailedNode(ctx, "gpu-vm", "gpu-vm", "svc-a-1"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteNodeGroupSecurityGroup(ctx, "gpu-vm", "gpu-vm", "svc-a"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"POST /tb/ns/gpu-vm/infra/gpu-vm/nodeGroupDynamicReview?",
		"POST /tb/ns/gpu-vm/infra/gpu-vm/nodeGroupDynamic?",
		"GET /tb/ns/gpu-vm/control/infra/gpu-vm/node/svc-a-1?action=suspend",
		"DELETE /tb/ns/gpu-vm/infra/gpu-vm/node/svc-a-1?",
		"DELETE /tb/ns/gpu-vm/infra/gpu-vm/node/svc-a-1?option=force",
		"DELETE /tb/ns/gpu-vm/resources/securityGroup/gpu-vm-svc-a?",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls:\n%s", strings.Join(seen, "\n"))
	}
}

// CB-Tumblebug's single-node answer has no infraId; the adapter fills it, or
// a deployment built from it goes to AI-App without one.
func TestNodeFillsInfraID(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/tb/ns/gpu-vm/infra/gpu-vm/node/svc-a-1" {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write([]byte(`{"id":"svc-a-1","status":"Running","publicIP":"203.0.113.10"}`))
	}))
	defer s.Close()
	c := tumblebug.NewClient(s.URL+"/tb", "user", "pw", 5*time.Second)
	n, err := c.Node(context.Background(), "gpu-vm", "gpu-vm", "svc-a-1")
	if err != nil {
		t.Fatal(err)
	}
	if n.InfraID != "gpu-vm" || n.ID != "svc-a-1" {
		t.Errorf("node: infraId %q id %q", n.InfraID, n.ID)
	}
}

// The failed node CB-Tumblebug 0.13.8 left on 11/30 (GCP us-central1-a
// stock-out), trimmed: the failure record must come through the adapter.
func TestFailedNodeCarriesFailure(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"ai-svc-gcp-01-2","nodeGroupId":"ai-svc-gcp-01","status":"Failed",
			"systemMessage":"Operation errors: The zone 'projects/p/zones/us-central1-a' does not have enough resources available to fulfill the request. (state:STOCKOUT)",
			"failure":{"class":"ZoneCapacity","retryable":true,"retryHint":"differentZone","cspErrorCode":"STOCKOUT","attemptedZone":"us-central1-a"}}`))
	}))
	defer s.Close()
	c := tumblebug.NewClient(s.URL+"/tb", "user", "pw", 5*time.Second)
	n, err := c.Node(context.Background(), "gpu-vm", "gpu-vm", "ai-svc-gcp-01-2")
	if err != nil {
		t.Fatal(err)
	}
	f := n.Failure
	if n.Status != "Failed" || f == nil || f.Class != tumblebug.FailureZoneCapacity || f.CSPErrorCode != "STOCKOUT" || f.AttemptedZone != "us-central1-a" || !strings.Contains(n.SystemMessage, "STOCKOUT") {
		t.Fatalf("failed node: %+v %+v", n, f)
	}
}
