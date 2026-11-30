package tumblebug

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// NodeGroupReq adds a node group to an existing infra
// (model.AddNodeGroupDynamicReq). Name becomes the node group name and the
// nodes are named name-1, name-2, ...
type NodeGroupReq struct {
	Name          string            `json:"name"`
	SpecID        string            `json:"specId"`
	ImageID       string            `json:"imageId"`
	NodeGroupSize int               `json:"nodeGroupSize,omitempty"`
	RootDiskSize  int               `json:"rootDiskSize,omitempty"`
	Description   string            `json:"description,omitempty"`
	Label         map[string]string `json:"label,omitempty"`
	// Zone pins the node to one zone of the spec's region. Empty lets
	// CB-Tumblebug pick a zone that offers the spec.
	Zone string `json:"zone,omitempty"`
}

// NodeGroupReview is the answer of nodeGroupDynamicReview
// (model.ReviewNodeGroupDynamicReqInfo), the fields the portal uses.
type NodeGroupReview struct {
	CanCreate     bool     `json:"canCreate"`
	Status        string   `json:"status"`
	Message       string   `json:"message"`
	Errors        []string `json:"errors"`
	Warnings      []string `json:"warnings"`
	EstimatedCost string   `json:"estimatedCost"`
}

// Writer is what the live executor changes in CB-Tumblebug.
type Writer interface {
	Node(ctx context.Context, ns, infra, node string) (Node, error)
	ReviewNodeGroup(ctx context.Context, ns, infra string, r NodeGroupReq) (NodeGroupReview, error)
	AddNodeGroup(ctx context.Context, ns, infra string, r NodeGroupReq) error
	ControlNode(ctx context.Context, ns, infra, node, action string) error
	// DeleteNode removes the node from the infra (after terminate, the
	// record stays as Terminated until it is deleted).
	DeleteNode(ctx context.Context, ns, infra, node string) error
	// DeleteFailedNode removes the record of a node whose creation failed,
	// without a terminate (there is no VM to terminate). Callers check the
	// node is Failed first: on a running node it would orphan the VM.
	DeleteFailedNode(ctx context.Context, ns, infra, node string) error
	// DeleteNodeGroupSecurityGroup removes the security group CB-Tumblebug
	// made for a node group ({infra}-{group}), which outlives the group's
	// nodes. Callers check the group has no node left.
	DeleteNodeGroupSecurityGroup(ctx context.Context, ns, infra, group string) error
}

// CreateTimeout bounds AddNodeGroup, which answers only once the VMs are
// provisioned.
const CreateTimeout = 30 * time.Minute

func infraPath(ns, infra string) string {
	return "/ns/" + url.PathEscape(ns) + "/infra/" + url.PathEscape(infra)
}

// Node reads one node. CB-Tumblebug's single-node answer carries no infraId
// (the node list does), so it is filled from the path.
func (c *Client) Node(ctx context.Context, ns, infra, node string) (Node, error) {
	var n Node
	if err := c.get(ctx, infraPath(ns, infra)+"/node/"+url.PathEscape(node), &n); err != nil {
		return n, err
	}
	if n.InfraID == "" {
		n.InfraID = infra
	}
	return n, nil
}

func (c *Client) ReviewNodeGroup(ctx context.Context, ns, infra string, r NodeGroupReq) (NodeGroupReview, error) {
	var rv NodeGroupReview
	return rv, c.do(ctx, c.timeout*4, http.MethodPost, infraPath(ns, infra)+"/nodeGroupDynamicReview", nil, r, &rv)
}

func (c *Client) AddNodeGroup(ctx context.Context, ns, infra string, r NodeGroupReq) error {
	return c.do(ctx, CreateTimeout, http.MethodPost, infraPath(ns, infra)+"/nodeGroupDynamic", nil, r, nil)
}

// ControlNode sends suspend, resume, reboot or terminate. CB-Tumblebug takes
// it as GET /ns/{ns}/control/infra/{infra}/node/{node}?action=.
func (c *Client) ControlNode(ctx context.Context, ns, infra, node, action string) error {
	path := "/ns/" + url.PathEscape(ns) + "/control/infra/" + url.PathEscape(infra) + "/node/" + url.PathEscape(node)
	return c.do(ctx, c.timeout*4, http.MethodGet, path, url.Values{"action": {action}}, nil, nil)
}

// DeleteNode is DELETE /ns/{ns}/infra/{infra}/node/{node}. A node already
// gone is ErrNotFound.
func (c *Client) DeleteNode(ctx context.Context, ns, infra, node string) error {
	return c.do(ctx, c.timeout*4, http.MethodDelete, infraPath(ns, infra)+"/node/"+url.PathEscape(node), nil, nil, nil)
}

// DeleteFailedNode is DELETE …/node/{node}?option=force, which skips the
// terminate CB-Tumblebug otherwise sends first.
func (c *Client) DeleteFailedNode(ctx context.Context, ns, infra, node string) error {
	return c.do(ctx, c.timeout*4, http.MethodDelete, infraPath(ns, infra)+"/node/"+url.PathEscape(node), url.Values{"option": {"force"}}, nil, nil)
}

// DeleteNodeGroupSecurityGroup is DELETE /ns/{ns}/resources/securityGroup/
// {infra}-{group}, without force: CB-Tumblebug itself refuses a group still
// associated with an object or in use by a VM on the CSP. Gone is ErrNotFound.
func (c *Client) DeleteNodeGroupSecurityGroup(ctx context.Context, ns, infra, group string) error {
	path := "/ns/" + url.PathEscape(ns) + "/resources/securityGroup/" + url.PathEscape(infra+"-"+group)
	return c.do(ctx, c.timeout*4, http.MethodDelete, path, nil, nil, nil)
}

var _ Writer = (*Client)(nil)
