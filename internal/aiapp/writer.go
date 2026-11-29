package aiapp

import (
	"context"
	"net/http"
	"net/url"
)

// NewDeployment is a POST /aiapp/deployments body. Unlike DeploymentRequest
// (what the portal reads back) it carries args and env.
type NewDeployment struct {
	Type      string        `json:"type"`
	Targets   []Target      `json:"targets"`
	Inference *NewInference `json:"inference,omitempty"`
	App       *NewApp       `json:"app,omitempty"`
}

type NewInference struct {
	ModelID    string   `json:"modelId"`
	ArtifactID string   `json:"artifactId"`
	RuntimeID  string   `json:"runtimeId,omitempty"`
	GPU        *bool    `json:"gpu,omitempty"`
	Args       []string `json:"args,omitempty"`
}

type NewApp struct {
	Name    string            `json:"name"`
	Version int               `json:"version,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
}

// Writer is what the live executor changes in AI-App.
type Writer interface {
	// CreateDeployment sends a NewDeployment, or a request read back with
	// DeploymentRequest, and returns the pending record.
	CreateDeployment(ctx context.Context, body any) (Deployment, error)
	// DeleteDeployment takes the deployment down (docker compose down).
	DeleteDeployment(ctx context.Context, id string) error
	// DeploymentRequest returns a past deployment's request as sent,
	// env and args included, to send it again for a restart. It stays in the
	// executor and never reaches the portal.
	DeploymentRequest(ctx context.Context, id string) (map[string]any, error)
}

func (c *Client) CreateDeployment(ctx context.Context, body any) (Deployment, error) {
	var d Deployment
	return d, c.do(ctx, http.MethodPost, "/deployments", nil, body, &d)
}

func (c *Client) DeleteDeployment(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/deployments/"+url.PathEscape(id), nil, nil, nil)
}

func (c *Client) DeploymentRequest(ctx context.Context, id string) (map[string]any, error) {
	var d struct {
		Request map[string]any `json:"request"`
	}
	if err := c.get(ctx, "/deployments/"+url.PathEscape(id), nil, &d); err != nil {
		return nil, err
	}
	return d.Request, nil
}

var _ Writer = (*Client)(nil)
