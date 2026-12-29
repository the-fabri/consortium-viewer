package protocol

import (
	"encoding/json"
	"strings"
)

// Member represents a current participant in the consortium snapshot.
// Membership presence does not imply model execution activity.
// Alias reuse creates a distinct Member.ID.
type Member struct {
	ID         string `json:"id"`
	Alias      string `json:"alias"`
	Harness    string `json:"harness"`
	Kind       string `json:"kind"`
	Delivery   string `json:"delivery"`
	PendingDMs int    `json:"pending_dms"`
	SendingDMs int    `json:"sending_dms"`
}

// ObserveSnapshot is the initial SSE event (`event: snapshot`) payload
// returned by POST /v2/observe {"action":"stream"}.
type ObserveSnapshot struct {
	Connection     string   `json:"connection"`
	Name           string   `json:"name"`
	ServerVersion  string   `json:"server_version,omitempty"`
	CanParticipate bool     `json:"can_participate"`
	ObserverCount  int      `json:"observer_count"`
	Members        []Member `json:"members"`
	Through        *string  `json:"through"`
	Cursor         string   `json:"cursor"`
	Reset          bool     `json:"reset"`
}

// TimelineItem represents either a DM or a membership lifecycle event
// returned by POST /v2/observe {"action":"history"} or live SSE events.
type TimelineItem struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`

	// DM fields (kind == "dm")
	From           string  `json:"from,omitempty"`
	To             string  `json:"to,omitempty"`
	FromID         string  `json:"from_id,omitempty"`
	ToID           string  `json:"to_id,omitempty"`
	Body           string  `json:"body,omitempty"`
	ReplyTo        *string `json:"reply_to,omitempty"`
	State          string  `json:"state,omitempty"`
	AcknowledgedAt *int64  `json:"acknowledged_at,omitempty"`

	// Membership event fields (member.joined, member.left, member.renamed)
	MemberID      string `json:"member_id,omitempty"`
	Alias         string `json:"alias,omitempty"`
	PreviousAlias string `json:"previous_alias,omitempty"`
	Harness       string `json:"harness,omitempty"`
	MemberKind    string `json:"member_kind,omitempty"`
	Delivery      string `json:"delivery,omitempty"`

	// Unix seconds timestamp
	Created int64 `json:"created"`
}

// MessageAcknowledgedEvent is the payload for SSE `event: message.acknowledged`.
type MessageAcknowledgedEvent struct {
	ID             string `json:"id"`
	AcknowledgedAt int64  `json:"acknowledged_at"`
}

// ObserversChangedEvent is the payload for SSE `event: observers.changed`.
type ObserversChangedEvent struct {
	ObserverCount int `json:"observer_count"`
}

// ObserveHistoryRequest paginates chronological history up to Through.
type ObserveHistoryRequest struct {
	Action     string `json:"action"`
	Connection string `json:"connection"`
	Limit      int    `json:"limit"`
	Through    string `json:"through"`
	After      string `json:"after,omitempty"`
}

// ObserveHistoryResponse is returned by POST /v2/observe {"action":"history"}.
type ObserveHistoryResponse struct {
	Items   []TimelineItem `json:"items"`
	Next    *string        `json:"next"`
	Through *string        `json:"through"`
}

// ParticipantWhoamiResponse is returned by POST /v2/participate {"action":"whoami"} and {"action":"join"}.
type ParticipantWhoamiResponse struct {
	Consortium string  `json:"consortium"`
	Alias      *string `json:"alias"`
	MemberID   *string `json:"member_id"`
}

// ParticipantInboxItem represents an item returned by POST /v2/participate {"action":"inbox"}.
// In list mode, DMs include preview & truncated instead of body.
// In open-by-id mode, DMs include full body instead of preview & truncated.
// Events (member.joined/left/renamed) include body, state="quiet", and no acknowledged_at.
type ParticipantInboxItem struct {
	Kind           string  `json:"kind"`
	ID             string  `json:"id"`
	From           string  `json:"from"`
	To             string  `json:"to,omitempty"`
	Created        int64   `json:"created"`
	ReplyTo        *string `json:"reply_to"`
	State          string  `json:"state"`
	AcknowledgedAt *int64  `json:"acknowledged_at,omitempty"`

	// Preview mode fields (DM list)
	Preview   string `json:"preview,omitempty"`
	Truncated *bool  `json:"truncated,omitempty"`

	// Full text field (DM opened by id, or membership event)
	Body string `json:"body,omitempty"`
}

// ParticipantInboxPage is returned by POST /v2/participate {"action":"inbox"} without id.
type ParticipantInboxPage struct {
	Items   []ParticipantInboxItem `json:"items"`
	Next    *string                `json:"next"`
	Through *string                `json:"through"`
}

// ParticipantActionRequest is the request payload for POST /v2/participate.
type ParticipantActionRequest struct {
	Action   string `json:"action"`
	MemberID string `json:"member_id,omitempty"`
	Alias    string `json:"alias,omitempty"`
	ToID     string `json:"to_id,omitempty"`
	ID       string `json:"id,omitempty"`
	Body     string `json:"body,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Latest   bool   `json:"latest,omitempty"`
	After    string `json:"after,omitempty"`
	Through  string `json:"through,omitempty"`
}

// APIError is a generic structured error response.
type APIError struct {
	Error   string `json:"error"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// ExtractErrorMessage extracts a safe human-readable error message from upstream JSON or plain text,
// gracefully handling empty or non-JSON bodies.
func ExtractErrorMessage(body []byte, fallback string) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return fallback
	}
	var parsed APIError
	if err := json.Unmarshal(body, &parsed); err == nil {
		if strings.TrimSpace(parsed.Error) != "" {
			return strings.TrimSpace(parsed.Error)
		}
		if strings.TrimSpace(parsed.Message) != "" {
			return strings.TrimSpace(parsed.Message)
		}
	}
	if len(trimmed) > 240 {
		trimmed = trimmed[:240] + "..."
	}
	return trimmed
}
