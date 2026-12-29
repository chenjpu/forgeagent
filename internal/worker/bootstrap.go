package worker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	v1 "github.com/chenjpu/forgeagent/gen/forgeagent/v1"
	"github.com/chenjpu/forgeagent/gen/forgeagent/v1/forgeagentv1connect"
	"github.com/chenjpu/forgeagent/internal/version"
)

// BootstrapInfo is the shared connection configuration returned by the
// control plane WorkerService.Bootstrap RPC. It never carries credentials.
type BootstrapInfo struct {
	WorkerID          string
	NATSURL           string
	KVPrefix          string
	RelayURL          string
	EventTTL          string
	AckWait           string
	MaxDeliver        int
	DLQTTL            string
	SweepInterval     string
	InflightTTL       string
	NATSUser          string
	GuardrailsBackend string
	// Version compatibility returned by the control plane.
	ServerVersion    string
	MinWorkerVersion string
	VersionStatus    string
	VersionWarning   string
}

// CompatibilityError returns an upgrade-required error when the control plane
// reports the worker version as unsupported. Outdated versions stay usable
// with a warning.
func (i *BootstrapInfo) CompatibilityError() error {
	if i == nil || i.VersionStatus != version.StatusUnsupported {
		return nil
	}
	warning := strings.TrimSpace(i.VersionWarning)
	if warning == "" {
		warning = fmt.Sprintf("worker version %s is not supported by server %s (minimum %s)", version.Version, i.ServerVersion, i.MinWorkerVersion)
	}
	return errors.New(warning)
}

// Bootstrap exchanges the worker bearer token for the shared connection
// settings at controlURL. The token is sent only in the Authorization header
// and is never logged; errors report only the Connect code.
func Bootstrap(ctx context.Context, controlURL, workerID, token string, httpClient connecthttp.HTTPClient) (*BootstrapInfo, error) {
	controlURL = strings.TrimRight(strings.TrimSpace(controlURL), "/")
	workerID = strings.TrimSpace(workerID)
	token = strings.TrimSpace(token)
	if controlURL == "" {
		return nil, errors.New("control_url is required for bootstrap")
	}
	if workerID == "" {
		return nil, errors.New("worker_id is required for bootstrap")
	}
	if token == "" {
		return nil, errors.New("worker_token is required for bootstrap")
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	client := forgeagentv1connect.NewWorkerServiceClient(
		connect.NewClient(connecthttp.NewTransport(httpClient, controlURL)),
	)
	ctx, callInfo := connect.NewClientContext(ctx)
	callInfo.RequestHeader().Set("Authorization", "Bearer "+token)
	resp, err := client.Bootstrap(ctx, &v1.BootstrapRequest{WorkerId: workerID, ClientVersion: version.Version})
	if err != nil {
		var cerr *connect.Error
		if errors.As(err, &cerr) {
			return nil, fmt.Errorf("bootstrap rejected: %s", cerr.Code().String())
		}
		return nil, fmt.Errorf("bootstrap request failed: %w", err)
	}
	return &BootstrapInfo{
		WorkerID:          resp.GetWorkerId(),
		NATSURL:           resp.GetNatsUrl(),
		KVPrefix:          resp.GetKvPrefix(),
		RelayURL:          resp.GetRelayUrl(),
		EventTTL:          resp.GetEventTtl(),
		AckWait:           resp.GetAckWait(),
		MaxDeliver:        int(resp.GetMaxDeliver()),
		DLQTTL:            resp.GetDlqTtl(),
		SweepInterval:     resp.GetSweepInterval(),
		InflightTTL:       resp.GetInflightTtl(),
		NATSUser:          resp.GetNatsUsername(),
		GuardrailsBackend: resp.GetGuardrailsBackend(),
		ServerVersion:     resp.GetServerVersion(),
		MinWorkerVersion:  resp.GetMinWorkerVersion(),
		VersionStatus:     resp.GetVersionStatus(),
		VersionWarning:    resp.GetVersionWarning(),
	}, nil
}

// ApplyBootstrap overlays the control-plane shared connection settings onto a
// registration-mode config and re-validates it. Local Gitea project entries are
// untouched; registered workers normally receive projects from the platform
// document watch instead.
func (c *Config) ApplyBootstrap(info *BootstrapInfo) error {
	if !c.IsRegistrationMode() {
		return errors.New("bootstrap requires control_url")
	}
	if info == nil {
		return errors.New("bootstrap info is nil")
	}
	if info.WorkerID != "" && strings.TrimSpace(c.WorkerID) != "" && info.WorkerID != strings.TrimSpace(c.WorkerID) {
		return fmt.Errorf("bootstrap worker_id %q does not match worker_id %q", info.WorkerID, c.WorkerID)
	}
	if info.NATSURL != "" {
		c.NATSURL = info.NATSURL
	}
	if info.KVPrefix != "" {
		c.KVPrefix = info.KVPrefix
	}
	if info.RelayURL != "" {
		c.RelayURL = info.RelayURL
	}
	if strings.TrimSpace(info.NATSUser) != "" {
		c.NATSUsername = strings.TrimSpace(info.NATSUser)
	}
	if info.EventTTL != "" {
		c.EventTTL = info.EventTTL
	}
	if info.AckWait != "" {
		c.AckWait = info.AckWait
	}
	if info.MaxDeliver > 0 {
		c.MaxDeliver = info.MaxDeliver
	}
	if info.DLQTTL != "" {
		c.DLQTTL = info.DLQTTL
	}
	if info.SweepInterval != "" {
		c.SweepInterval = info.SweepInterval
	}
	c.inflightTTL = 0
	if strings.TrimSpace(info.InflightTTL) != "" {
		d, err := time.ParseDuration(strings.TrimSpace(info.InflightTTL))
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid bootstrap inflight_ttl %q", info.InflightTTL)
		}
		c.inflightTTL = d
	}
	return c.Validate()
}
