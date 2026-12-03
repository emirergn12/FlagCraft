package domain

import "time"

// Event actions
const (
	EventFlagCreated      = "FLAG_CREATED"
	EventFlagUpdated      = "FLAG_UPDATED"
	EventFlagDeleted      = "FLAG_DELETED"
	EventFlagToggled      = "FLAG_TOGGLED"
	EventAutoRollback     = "AUTO_ROLLBACK"
	EventDeadFlagDetected = "DEAD_FLAG_DETECTED"
	EventDeadFlagPR       = "DEAD_FLAG_PR_CREATED"
	EventInitialSync      = "INITIAL_SYNC"
	EventHeartbeatPing    = "PING"
)

// FlagEvent represents an event dispatched through Redis Pub/Sub and SSE
type FlagEvent struct {
	Type          string    `json:"type"`
	TenantID      string    `json:"tenant_id"`
	EnvironmentID string    `json:"environment_id"`
	FlagKey       string    `json:"flag_key,omitempty"`
	Flag          *Flag     `json:"flag,omitempty"`
	Flags         []*Flag   `json:"flags,omitempty"` // Used for initial sync
	Actor         string    `json:"actor,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	Timestamp     time.Time `json:"timestamp"`
}

// SSEMessage represents a formatted Server-Sent Event frame
type SSEMessage struct {
	Event string `json:"event"`
	Data  []byte `json:"data"`
	ID    string `json:"id,omitempty"`
	Retry int    `json:"retry,omitempty"`
}

