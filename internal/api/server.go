// Package api is the AI-API open API Facade (TM-AI-MCMP-02 4-2, 4-3): the
// consortium framework APIs behind one OpenAPI 3.0 style, under
// /v1/{domain}/{resource}[/{id}[/{action}]], every answer in the envelope
// {data, meta, error}. Domains: infra (CB-Tumblebug, ETRI) and app (AI-App,
// Innogrid). Callers are the portal BFF, and later the CLI, MCP tools and
// third-party systems. Authentication sits in front (API Gateway), not here.
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"ai-api/internal/aiapp"
	"ai-api/internal/tumblebug"
	"ai-api/internal/upstream"
)

// Infra is the CB-Tumblebug adapter.
type Infra interface {
	tumblebug.Reader
	tumblebug.Writer
}

// App is the AI-App adapter.
type App interface {
	aiapp.Reader
	aiapp.Writer
}

type Server struct {
	Infra Infra
	App   App
	// NS is the CB-Tumblebug namespace when a request gives no ?ns=.
	NS   string
	Mode string
	// Actions allows the writes (create, deploy, control, remove). Off: 501.
	Actions bool
	Log     *slog.Logger
}

type Meta struct {
	TraceID string `json:"traceId"`
	Mode    string `json:"mode,omitempty"`
	Total   *int   `json:"total,omitempty"`
	Limit   *int   `json:"limit,omitempty"`
	Offset  *int   `json:"offset,omitempty"`
}

type APIError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

type envelope struct {
	Data  any       `json:"data"`
	Meta  Meta      `json:"meta"`
	Error *APIError `json:"error"`
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", s.status)

	mux.HandleFunc("GET /v1/infra/connections", s.connections)
	mux.HandleFunc("GET /v1/infra/nodes", s.nodes)
	mux.HandleFunc("GET /v1/infra/infras/{infraId}/nodes/{nodeId}", s.node)
	mux.HandleFunc("GET /v1/infra/specs/{specId}", s.spec)
	mux.HandleFunc("POST /v1/infra/infras/{infraId}/node-groups/review", s.write(s.reviewNodeGroup))
	mux.HandleFunc("POST /v1/infra/infras/{infraId}/node-groups", s.write(s.addNodeGroup))
	mux.HandleFunc("POST /v1/infra/infras/{infraId}/nodes/{nodeId}/{action}", s.write(s.controlNode))
	mux.HandleFunc("DELETE /v1/infra/infras/{infraId}/nodes/{nodeId}", s.write(s.deleteNode))
	mux.HandleFunc("DELETE /v1/infra/infras/{infraId}/node-groups/{group}/security-group", s.write(s.deleteNodeGroupSG))

	mux.HandleFunc("GET /v1/app/runtimes", s.runtimes)
	mux.HandleFunc("GET /v1/app/models", s.models)
	mux.HandleFunc("GET /v1/app/models/{id}", s.model)
	mux.HandleFunc("GET /v1/app/apps", s.apps)
	mux.HandleFunc("GET /v1/app/deployments", s.deployments)
	mux.HandleFunc("GET /v1/app/deployments/{id}", s.deployment)
	mux.HandleFunc("GET /v1/app/deployments/{id}/progress", s.progress)
	mux.HandleFunc("GET /v1/app/deployments/{id}/logs", s.logs)
	mux.HandleFunc("POST /v1/app/deployments", s.write(s.createDeployment))
	mux.HandleFunc("POST /v1/app/deployments/{id}/redeploy", s.write(s.redeploy))
	mux.HandleFunc("DELETE /v1/app/deployments/{id}", s.write(s.removeDeployment))
	mux.HandleFunc("GET /v1/app/endpoints", s.endpoints)
	mux.HandleFunc("POST /v1/app/endpoints/api-key", s.apiKey)

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, http.StatusNotFound, "NOT_FOUND", "없는 경로입니다", nil)
	})
	return s.middleware(mux)
}

// ---- envelope, trace, errors ----

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(code int) { r.code = code; r.ResponseWriter.WriteHeader(code) }

func newTraceID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Trace-Id")
		if id == "" || len(id) > 64 {
			id = newTraceID()
		}
		w.Header().Set("X-Trace-Id", id)
		r = r.WithContext(upstream.WithTraceID(r.Context(), id))
		rec := &statusRecorder{ResponseWriter: w, code: 200}
		start := time.Now()
		defer func() {
			if v := recover(); v != nil {
				s.Log.Error("panic", "traceId", id, "panic", v)
				s.fail(rec, r, http.StatusInternalServerError, "INTERNAL", "내부 오류가 발생했습니다", nil)
			}
			s.Log.Info("request", "traceId", id, "method", r.Method, "path", r.URL.Path, "status", rec.code, "ms", time.Since(start).Milliseconds())
		}()
		next.ServeHTTP(rec, r)
	})
}

func (s *Server) send(w http.ResponseWriter, r *http.Request, code int, data any, meta Meta) {
	meta.TraceID = upstream.TraceID(r.Context())
	meta.Mode = s.Mode
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(envelope{Data: data, Meta: meta})
}

func (s *Server) ok(w http.ResponseWriter, r *http.Request, data any) {
	s.send(w, r, http.StatusOK, data, Meta{})
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, data any, n int) {
	s.send(w, r, http.StatusOK, data, Meta{Total: &n})
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, code int, errCode, msg string, details map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(envelope{Meta: Meta{TraceID: upstream.TraceID(r.Context()), Mode: s.Mode},
		Error: &APIError{Code: errCode, Message: msg, Details: details}})
}

// handleErr maps an adapter error to the standard codes (4-2): a framework
// that refuses a request keeps its status and message (UPSTREAM_REJECTED), a
// framework that fails or does not answer is 502 / 504.
func (s *Server) handleErr(w http.ResponseWriter, r *http.Request, err error) {
	var up *upstream.Error
	switch {
	case errors.Is(err, tumblebug.ErrNotFound), errors.Is(err, aiapp.ErrNotFound):
		s.fail(w, r, http.StatusNotFound, "NOT_FOUND", "대상을 찾을 수 없습니다", nil)
	case errors.As(err, &up):
		s.Log.Warn("upstream", "traceId", upstream.TraceID(r.Context()), "err", err)
		details := map[string]any{"upstream": up.Service, "operation": up.Operation}
		if up.Message != "" {
			details["message"] = up.Message
		}
		switch {
		case up.Timeout || errors.Is(err, context.DeadlineExceeded):
			s.fail(w, r, http.StatusGatewayTimeout, "UPSTREAM_TIMEOUT", up.Service+"이(가) 응답하지 않습니다", details)
		case up.Status >= 400 && up.Status < 500 && up.Status != 401 && up.Status != 403:
			msg := up.Message
			if msg == "" {
				msg = up.Service + "이(가) 요청을 거절했습니다"
			}
			s.fail(w, r, up.Status, "UPSTREAM_REJECTED", msg, details)
		default:
			s.fail(w, r, http.StatusBadGateway, "UPSTREAM_ERROR", up.Service+" 호출에 실패했습니다", details)
		}
	default:
		s.Log.Error("internal", "traceId", upstream.TraceID(r.Context()), "err", err)
		s.fail(w, r, http.StatusInternalServerError, "INTERNAL", "내부 오류가 발생했습니다", nil)
	}
}

// write guards a state-changing route: live mode sends it only with
// AIAPI_MODE=live-write.
func (s *Server) write(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.Actions {
			s.fail(w, r, http.StatusNotImplemented, "NOT_ENABLED", "상태를 바꾸는 요청이 꺼져 있습니다 (AIAPI_MODE=live-write일 때만 보냄)", nil)
			return
		}
		h(w, r)
	}
}

func (s *Server) ns(r *http.Request) string {
	if v := r.URL.Query().Get("ns"); v != "" {
		return v
	}
	return s.NS
}

func decodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	return dec.Decode(v)
}

func intParam(r *http.Request, key string, def, lo, hi int) (int, bool) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, false
	}
	return n, true
}

func boolParam(r *http.Request, key string) (*bool, bool) {
	v := r.URL.Query().Get(key)
	if v == "" {
		return nil, true
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return nil, false
	}
	return &b, true
}

// MaskKey keeps the last four characters of a key.
func MaskKey(k string) string {
	if k == "" || strings.HasPrefix(k, "****") {
		return k
	}
	if len(k) <= 4 {
		return "****"
	}
	return "****" + k[len(k)-4:]
}

// secretPattern finds NAME=value or "name": "value" pairs whose name looks
// like a key, token, password or secret.
var secretPattern = regexp.MustCompile(`(?i)((?:api_?key|token|password|secret)["']?\s*[:=]\s*["']?)([A-Za-z0-9._~+/=-]{8,})`)

func maskLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = secretPattern.ReplaceAllStringFunc(l, func(m string) string {
			sub := secretPattern.FindStringSubmatch(m)
			return sub[1] + MaskKey(sub[2])
		})
	}
	return out
}

func lastN(xs []string, n int) []string {
	if len(xs) <= n {
		return xs
	}
	return xs[len(xs)-n:]
}

// ---- status ----

type statusView struct {
	Mode      string            `json:"mode"`
	Actions   bool              `json:"actions"`
	Namespace string            `json:"namespace"`
	Infra     *tumblebug.Readyz `json:"infra,omitempty"`
	InfraErr  string            `json:"infraError,omitempty"`
	App       *aiapp.Status     `json:"app,omitempty"`
	AppErr    string            `json:"appError,omitempty"`
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	v := statusView{Mode: s.Mode, Actions: s.Actions, Namespace: s.NS}
	if rz, err := s.Infra.Readyz(r.Context()); err == nil {
		v.Infra = &rz
	} else {
		v.InfraErr = "연결 실패"
		s.Log.Warn("status tumblebug", "err", err)
	}
	if st, err := s.App.Status(r.Context()); err == nil {
		st.Semaphore.UIURL = "" // loopback address of the AI-App host
		v.App = &st
	} else {
		v.AppErr = "연결 실패"
		s.Log.Warn("status ai-app", "err", err)
	}
	s.ok(w, r, v)
}

// ---- infra (CB-Tumblebug) ----

func (s *Server) connections(w http.ResponseWriter, r *http.Request) {
	out, err := s.Infra.ConnConfigs(r.Context())
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	if p := r.URL.Query().Get("provider"); p != "" {
		kept := out[:0]
		for _, c := range out {
			if strings.EqualFold(c.ProviderName, p) {
				kept = append(kept, c)
			}
		}
		out = kept
	}
	s.list(w, r, out, len(out))
}

func (s *Server) nodes(w http.ResponseWriter, r *http.Request) {
	out, err := s.Infra.Nodes(r.Context(), s.ns(r))
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	if infra := r.URL.Query().Get("infraId"); infra != "" {
		kept := out[:0]
		for _, n := range out {
			if n.InfraID == infra {
				kept = append(kept, n)
			}
		}
		out = kept
	}
	s.list(w, r, out, len(out))
}

func (s *Server) node(w http.ResponseWriter, r *http.Request) {
	n, err := s.Infra.Node(r.Context(), s.ns(r), r.PathValue("infraId"), r.PathValue("nodeId"))
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.ok(w, r, n)
}

func (s *Server) spec(w http.ResponseWriter, r *http.Request) {
	sp, err := s.Infra.Spec(r.Context(), r.PathValue("specId"))
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.ok(w, r, sp)
}

func (s *Server) nodeGroupReq(w http.ResponseWriter, r *http.Request) (tumblebug.NodeGroupReq, bool) {
	var req tumblebug.NodeGroupReq
	if err := decodeJSON(r, &req); err != nil || req.Name == "" || req.SpecID == "" || req.ImageID == "" {
		s.fail(w, r, http.StatusBadRequest, "VALIDATION", "name, specId, imageId가 필요합니다", nil)
		return req, false
	}
	if req.NodeGroupSize == 0 {
		req.NodeGroupSize = 1
	}
	return req, true
}

func (s *Server) reviewNodeGroup(w http.ResponseWriter, r *http.Request) {
	req, ok := s.nodeGroupReq(w, r)
	if !ok {
		return
	}
	rv, err := s.Infra.ReviewNodeGroup(r.Context(), s.ns(r), r.PathValue("infraId"), req)
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.ok(w, r, rv)
}

// addNodeGroup answers once CB-Tumblebug has provisioned the nodes, which
// takes minutes; callers wait for it, then read the node.
func (s *Server) addNodeGroup(w http.ResponseWriter, r *http.Request) {
	req, ok := s.nodeGroupReq(w, r)
	if !ok {
		return
	}
	if err := s.Infra.AddNodeGroup(r.Context(), s.ns(r), r.PathValue("infraId"), req); err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.send(w, r, http.StatusCreated, map[string]string{"infraId": r.PathValue("infraId"), "nodeGroupId": req.Name}, Meta{})
}

var nodeActions = map[string]bool{"suspend": true, "resume": true, "reboot": true, "terminate": true}

func (s *Server) controlNode(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if !nodeActions[action] {
		s.fail(w, r, http.StatusBadRequest, "VALIDATION", "action은 suspend · resume · reboot · terminate 중 하나입니다", nil)
		return
	}
	if err := s.Infra.ControlNode(r.Context(), s.ns(r), r.PathValue("infraId"), r.PathValue("nodeId"), action); err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.send(w, r, http.StatusAccepted, map[string]string{"action": action}, Meta{})
}

// deleteNode removes a node record; terminate it first (…/terminate).
// ?force=true removes the record of a node whose creation failed, without
// a terminate; it is refused for any node not in Failed, since dropping the
// record of a running VM would leave the VM (and its cost) behind.
func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request) {
	ns, infra, node := s.ns(r), r.PathValue("infraId"), r.PathValue("nodeId")
	force, ok := boolParam(r, "force")
	if !ok {
		s.fail(w, r, http.StatusBadRequest, "VALIDATION", "force는 true/false입니다", nil)
		return
	}
	del := s.Infra.DeleteNode
	if force != nil && *force {
		n, err := s.Infra.Node(r.Context(), ns, infra, node)
		if err != nil {
			s.handleErr(w, r, err)
			return
		}
		if n.Status != "Failed" {
			s.fail(w, r, http.StatusConflict, "CONFLICT", "force 삭제는 생성에 실패한(Failed) 노드에만 씁니다. 지금 상태: "+n.Status, nil)
			return
		}
		del = s.Infra.DeleteFailedNode
	}
	if err := del(r.Context(), ns, infra, node); err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.send(w, r, http.StatusOK, map[string]string{"nodeId": node}, Meta{})
}

// deleteNodeGroupSG removes the security group of a node group that has no
// node left (a failed creation, or a deleted service). It is refused while
// any node of the group exists, so it never touches a running group.
func (s *Server) deleteNodeGroupSG(w http.ResponseWriter, r *http.Request) {
	ns, infra, group := s.ns(r), r.PathValue("infraId"), r.PathValue("group")
	nodes, err := s.Infra.Nodes(r.Context(), ns)
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	for _, n := range nodes {
		if n.InfraID == infra && n.NodeGroupID == group {
			s.fail(w, r, http.StatusConflict, "CONFLICT", "노드가 남아 있는 노드 그룹의 보안 그룹은 지우지 않습니다: "+n.ID, nil)
			return
		}
	}
	if err := s.Infra.DeleteNodeGroupSecurityGroup(r.Context(), ns, infra, group); err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.send(w, r, http.StatusOK, map[string]string{"securityGroupId": infra + "-" + group}, Meta{})
}

// ---- app (AI-App) ----

func (s *Server) runtimes(w http.ResponseWriter, r *http.Request) {
	out, err := s.App.Runtimes(r.Context())
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.list(w, r, out, len(out))
}

// models passes the AI-App filters through and adds q, a name search over
// the whole filtered catalog (AI-App has none).
func (s *Server) models(w http.ResponseWriter, r *http.Request) {
	limit, ok1 := intParam(r, "limit", 50, 1, 1000)
	offset, ok2 := intParam(r, "offset", 0, 0, 1<<30)
	deployable, ok3 := boolParam(r, "deployable")
	verified, ok4 := boolParam(r, "verified")
	if !ok1 || !ok2 || !ok3 || !ok4 {
		s.fail(w, r, http.StatusBadRequest, "VALIDATION", "limit 1~1000, offset 0 이상, deployable · verified는 true/false입니다", nil)
		return
	}
	qv := r.URL.Query()
	mq := aiapp.ModelQuery{Task: qv.Get("task"), RuntimeID: qv.Get("runtimeId"), Deployable: deployable, Verified: verified, Limit: limit, Offset: offset}
	q := strings.ToLower(strings.TrimSpace(qv.Get("q")))
	if q == "" {
		l, err := s.App.Models(r.Context(), mq)
		if err != nil {
			s.handleErr(w, r, err)
			return
		}
		s.send(w, r, http.StatusOK, l.Models, Meta{Total: &l.Total, Limit: &l.Limit, Offset: &l.Offset})
		return
	}
	all := mq
	all.Limit, all.Offset = 1000, 0
	var hits []aiapp.Model
	for {
		l, err := s.App.Models(r.Context(), all)
		if err != nil {
			s.handleErr(w, r, err)
			return
		}
		for _, m := range l.Models {
			if strings.Contains(strings.ToLower(m.ID+" "+m.Name), q) {
				hits = append(hits, m)
			}
		}
		all.Offset += len(l.Models)
		if len(l.Models) == 0 || all.Offset >= l.Total {
			break
		}
	}
	total := len(hits)
	start := min(offset, total)
	end := min(start+limit, total)
	s.send(w, r, http.StatusOK, hits[start:end], Meta{Total: &total, Limit: &limit, Offset: &offset})
}

func (s *Server) model(w http.ResponseWriter, r *http.Request) {
	m, err := s.App.Model(r.Context(), r.PathValue("id"))
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.ok(w, r, m)
}

func (s *Server) apps(w http.ResponseWriter, r *http.Request) {
	out, err := s.App.Apps(r.Context())
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.list(w, r, out, len(out))
}

// deployments and deployment return the records without env and compose
// text (aiapp.DeploymentRequest does not decode them).
func (s *Server) deployments(w http.ResponseWriter, r *http.Request) {
	out, err := s.App.Deployments(r.Context(), s.ns(r))
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.list(w, r, out, len(out))
}

func (s *Server) deployment(w http.ResponseWriter, r *http.Request) {
	d, err := s.App.Deployment(r.Context(), r.PathValue("id"))
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.ok(w, r, d)
}

func (s *Server) progress(w http.ResponseWriter, r *http.Request) {
	p, err := s.App.Progress(r.Context(), r.PathValue("id"))
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.ok(w, r, p)
}

// logs masks keys, tokens and passwords in the playbook output.
func (s *Server) logs(w http.ResponseWriter, r *http.Request) {
	tail, ok := intParam(r, "tail", 200, 1, 5000)
	if !ok {
		s.fail(w, r, http.StatusBadRequest, "VALIDATION", "tail은 1~5000입니다", nil)
		return
	}
	lg, err := s.App.Logs(r.Context(), r.PathValue("id"))
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	for j := range lg.Nodes {
		for k := range lg.Nodes[j].Steps {
			st := &lg.Nodes[j].Steps[k]
			st.Output = maskLines(lastN(st.Output, tail))
		}
	}
	s.ok(w, r, lg)
}

func (s *Server) createDeployment(w http.ResponseWriter, r *http.Request) {
	var req aiapp.NewDeployment
	if err := decodeJSON(r, &req); err != nil || (req.Type != "inference" && req.Type != "app") || len(req.Targets) == 0 {
		s.fail(w, r, http.StatusBadRequest, "VALIDATION", "type(inference · app)과 targets가 필요합니다", nil)
		return
	}
	d, err := s.App.CreateDeployment(r.Context(), req)
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.send(w, r, http.StatusAccepted, d, Meta{})
}

// redeploy sends a past deployment's request again, as AI-App has no
// separate start: the same slot (node, runtime or app) is replaced and the
// weights stay on the node. env, when given, replaces those app env keys
// (a resumed VM has a new address) and keeps the rest, such as the Langflow
// password, which therefore never has to leave AI-API.
func (s *Server) redeploy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Env map[string]string `json:"env"`
	}
	if r.ContentLength != 0 {
		if err := decodeJSON(r, &body); err != nil {
			s.fail(w, r, http.StatusBadRequest, "VALIDATION", "요청 본문이 올바른 JSON이 아닙니다", nil)
			return
		}
	}
	req, err := s.App.DeploymentRequest(r.Context(), r.PathValue("id"))
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	delete(req, "dryRun")
	if len(body.Env) > 0 {
		app, _ := req["app"].(map[string]any)
		if app == nil {
			s.fail(w, r, http.StatusBadRequest, "VALIDATION", "env는 응용 배포에만 줄 수 있습니다", nil)
			return
		}
		env, _ := app["env"].(map[string]any)
		if env == nil {
			env = map[string]any{}
		}
		for k, v := range body.Env {
			env[k] = v
		}
		app["env"] = env
	}
	d, err := s.App.CreateDeployment(r.Context(), req)
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.send(w, r, http.StatusAccepted, d, Meta{})
}

func (s *Server) removeDeployment(w http.ResponseWriter, r *http.Request) {
	if err := s.App.DeleteDeployment(r.Context(), r.PathValue("id")); err != nil {
		s.handleErr(w, r, err)
		return
	}
	s.send(w, r, http.StatusAccepted, map[string]string{"id": r.PathValue("id")}, Meta{})
}

// endpoints lists the running services with the vLLM key masked; the whole
// key is only given by POST /v1/app/endpoints/api-key.
func (s *Server) endpoints(w http.ResponseWriter, r *http.Request) {
	out, err := s.App.Endpoints(r.Context(), s.ns(r))
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	for i := range out {
		out[i].APIKey = MaskKey(out[i].APIKey)
	}
	s.list(w, r, out, len(out))
}

// apiKey gives the whole vLLM key of one node's inference service, for a
// caller that registers it in an application. POST so nothing prefetches or
// caches it; no-store; the log keeps who asked, never the key.
func (s *Server) apiKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		InfraID string `json:"infraId"`
		NodeID  string `json:"nodeId"`
	}
	if err := decodeJSON(r, &body); err != nil || body.InfraID == "" || body.NodeID == "" {
		s.fail(w, r, http.StatusBadRequest, "VALIDATION", "infraId와 nodeId가 필요합니다", nil)
		return
	}
	eps, err := s.App.Endpoints(r.Context(), s.ns(r))
	if err != nil {
		s.handleErr(w, r, err)
		return
	}
	for _, e := range eps {
		if e.Type == "inference" && e.InfraID == body.InfraID && e.NodeID == body.NodeID {
			if e.APIKey == "" {
				break
			}
			s.Log.Info("api key shown", "traceId", upstream.TraceID(r.Context()), "infraId", body.InfraID, "nodeId", body.NodeID)
			w.Header().Set("Cache-Control", "no-store")
			s.ok(w, r, map[string]string{"apiKey": e.APIKey})
			return
		}
	}
	s.fail(w, r, http.StatusNotFound, "NOT_FOUND", "API Key가 있는 추론 서비스가 없습니다 (Ollama는 키를 쓰지 않음)", nil)
}
