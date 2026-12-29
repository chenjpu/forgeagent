package gitea

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// HookDeliveryRequest is the request side of one persisted Gitea webhook
// delivery. It is only returned via the control plane's explicit operator-only
// debug RPC and never stored by ForgeAgent.
type HookDeliveryRequest struct {
	URL        string            `json:"url"`
	HTTPMethod string            `json:"http_method"`
	Headers    map[string]string `json:"headers"`
	Body       string            `json:"body"`
}

// HookDeliveryResponse is the response side of one Gitea webhook delivery.
type HookDeliveryResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

// HookDelivery is one webhook delivery record returned by Gitea's
// /repos/{owner}/{repo}/hooks/{id}/deliveries/{uuid} API.
type HookDelivery struct {
	UUID        string                `json:"uuid"`
	EventType   string                `json:"event_type"`
	IsDelivered bool                  `json:"is_delivered"`
	IsSucceeded bool                  `json:"is_succeeded"`
	DeliveredAt *time.Time            `json:"delivered_at"`
	Request     *HookDeliveryRequest  `json:"request"`
	Response    *HookDeliveryResponse `json:"response"`
}

// GetHookDelivery fetches one persisted webhook delivery from Gitea by hook ID
// and delivery UUID. Older Gitea/Forgejo versions may not implement this API and
// return 404/405; callers should degrade gracefully.
func (c *Client) GetHookDelivery(ctx context.Context, hookID int64, uuid string) (*HookDelivery, error) {
	uuid = strings.TrimSpace(uuid)
	if hookID <= 0 || uuid == "" {
		return nil, fmt.Errorf("hook id and delivery uuid are required")
	}
	path := "/hooks/" + strconv.FormatInt(hookID, 10) + "/deliveries/" + url.PathEscape(uuid)
	var out HookDelivery
	if err := c.do(ctx, http.MethodGet, c.apiURL(path, nil), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
