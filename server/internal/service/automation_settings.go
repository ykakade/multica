package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	WorkspaceSettingAutomationQuietHours             = "automation_quiet_hours"
	WorkspaceSettingAutomationSilentOnSelfHandled    = "automation_silent_on_self_handled"
	WorkspaceSettingAutomationCheckinDedupeInbox     = "automation_checkin_dedupe_inbox"
	WorkspaceSettingAutomationExternalChannelSilence = "automation_external_channel_silence"
	// WorkspaceSettingReviewTimeoutHours opts a workspace into nudging the
	// reviewer after an issue has stayed in_review for this many hours. Zero or
	// absent disables the sweep.
	WorkspaceSettingReviewTimeoutHours = "automation_review_timeout_hours"
	// WorkspaceSettingReviewerPropertyID names the workspace actor property
	// whose value on an issue is its reviewer.
	WorkspaceSettingReviewerPropertyID = "automation_reviewer_property_id"
	// MaxReviewTimeoutHours bounds a configured timeout to one year.
	MaxReviewTimeoutHours = 24 * 365
)

// WorkspaceAutomationSettings holds workspace-level defaults for Multica 1.0
// Automation guardrails, persisted inside workspace.settings JSONB so older
// clients and rollouts remain 100% backward compatible.
type WorkspaceAutomationSettings struct {
	QuietHours             *CheckinQuietHours `json:"automation_quiet_hours,omitempty"`
	SilentOnSelfHandled    bool               `json:"automation_silent_on_self_handled"`
	CheckinDedupeInbox     bool               `json:"automation_checkin_dedupe_inbox"`
	ExternalChannelSilence bool               `json:"automation_external_channel_silence"`
	ReviewTimeoutHours     *float64           `json:"automation_review_timeout_hours,omitempty"`
	ReviewerPropertyID     string             `json:"automation_reviewer_property_id,omitempty"`
}

func validReviewTimeoutHours(hours float64) bool {
	return hours > 0 && hours <= MaxReviewTimeoutHours && !math.IsNaN(hours) && !math.IsInf(hours, 0)
}

// ParseWorkspaceAutomationSettings extracts automation defaults from raw
// workspace.settings JSONB. Boolean silence guardrails default to true when
// omitted; default quiet hours are off until explicitly configured.
func ParseWorkspaceAutomationSettings(raw []byte) WorkspaceAutomationSettings {
	out := WorkspaceAutomationSettings{
		SilentOnSelfHandled:    true,
		CheckinDedupeInbox:     true,
		ExternalChannelSilence: true,
	}
	if len(raw) == 0 {
		return out
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return out
	}
	if qRaw, ok := m[WorkspaceSettingAutomationQuietHours]; ok && len(bytes.TrimSpace(qRaw)) > 0 && !bytes.Equal(bytes.TrimSpace(qRaw), []byte("null")) {
		var h CheckinQuietHours
		if err := json.Unmarshal(qRaw, &h); err == nil && h.Valid() {
			out.QuietHours = &h
		}
	}
	if v, ok := m[WorkspaceSettingAutomationSilentOnSelfHandled]; ok {
		var b bool
		if json.Unmarshal(v, &b) == nil {
			out.SilentOnSelfHandled = b
		}
	}
	if v, ok := m[WorkspaceSettingAutomationCheckinDedupeInbox]; ok {
		var b bool
		if json.Unmarshal(v, &b) == nil {
			out.CheckinDedupeInbox = b
		}
	}
	if v, ok := m[WorkspaceSettingAutomationExternalChannelSilence]; ok {
		var b bool
		if json.Unmarshal(v, &b) == nil {
			out.ExternalChannelSilence = b
		}
	}
	if v, ok := m[WorkspaceSettingReviewTimeoutHours]; ok {
		var h float64
		if json.Unmarshal(v, &h) == nil && validReviewTimeoutHours(h) {
			out.ReviewTimeoutHours = &h
		}
	}
	if v, ok := m[WorkspaceSettingReviewerPropertyID]; ok {
		var id string
		if json.Unmarshal(v, &id) == nil {
			if parsed, err := uuid.Parse(strings.TrimSpace(id)); err == nil {
				out.ReviewerPropertyID = parsed.String()
			}
		}
	}
	return out
}

// ValidateWorkspaceAutomationSettings validates automation keys in an incoming
// workspace settings patch map.
func ValidateWorkspaceAutomationSettings(incoming map[string]any) error {
	_, err := ValidateWorkspaceAutomationSettingsForUpdate(incoming)
	return err
}

// ValidateWorkspaceAutomationSettingsForUpdate validates automation keys,
// canonicalizes the reviewer property id in incoming, and returns its parsed
// UUID so callers that load the property do not parse it again.
func ValidateWorkspaceAutomationSettingsForUpdate(incoming map[string]any) (*uuid.UUID, error) {
	if raw, ok := incoming[WorkspaceSettingAutomationQuietHours]; ok && raw != nil {
		b, err := json.Marshal(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid %s", WorkspaceSettingAutomationQuietHours)
		}
		var h CheckinQuietHours
		if err := json.Unmarshal(b, &h); err != nil || !h.Valid() {
			return nil, fmt.Errorf("invalid %s: start, end (HH:MM, non-equal), and valid IANA timezone are required", WorkspaceSettingAutomationQuietHours)
		}
	}
	for _, key := range []string{
		WorkspaceSettingAutomationSilentOnSelfHandled,
		WorkspaceSettingAutomationCheckinDedupeInbox,
		WorkspaceSettingAutomationExternalChannelSilence,
	} {
		if raw, ok := incoming[key]; ok && raw != nil {
			if _, isBool := raw.(bool); !isBool {
				return nil, fmt.Errorf("invalid %s: must be a boolean", key)
			}
		}
	}
	timeoutEnabled := false
	if raw, ok := incoming[WorkspaceSettingReviewTimeoutHours]; ok && raw != nil {
		b, err := json.Marshal(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid %s: must be a positive number of hours (0 disables)", WorkspaceSettingReviewTimeoutHours)
		}
		var hours float64
		if err := json.Unmarshal(b, &hours); err != nil || math.IsNaN(hours) || math.IsInf(hours, 0) || hours < 0 || hours > MaxReviewTimeoutHours {
			return nil, fmt.Errorf("invalid %s: must be a number between 0 and %d hours (0 disables)", WorkspaceSettingReviewTimeoutHours, MaxReviewTimeoutHours)
		}
		timeoutEnabled = hours > 0
	}
	var reviewerProperty *uuid.UUID
	if raw, ok := incoming[WorkspaceSettingReviewerPropertyID]; ok && raw != nil {
		id, isString := raw.(string)
		if !isString {
			return nil, fmt.Errorf("invalid %s: must be an actor property id", WorkspaceSettingReviewerPropertyID)
		}
		trimmed := strings.TrimSpace(id)
		if trimmed != "" {
			parsed, err := uuid.Parse(trimmed)
			if err != nil {
				return nil, fmt.Errorf("invalid %s: must be a property UUID", WorkspaceSettingReviewerPropertyID)
			}
			reviewerProperty = &parsed
			incoming[WorkspaceSettingReviewerPropertyID] = parsed.String()
		}
	}
	if timeoutEnabled && reviewerProperty == nil {
		return nil, fmt.Errorf("invalid %s: %s must name an actor property when %s is greater than 0", WorkspaceSettingReviewTimeoutHours, WorkspaceSettingReviewerPropertyID, WorkspaceSettingReviewTimeoutHours)
	}
	return reviewerProperty, nil
}

// ResolveEffectiveQuietHours resolves a per-item quiet hours override against
// the workspace default. An explicit non-null override (even with enabled=false)
// wins over the workspace default so an individual routine can explicitly opt
// into 24/7 operation.
func ResolveEffectiveQuietHours(override []byte, wsDefault *CheckinQuietHours) (hours CheckinQuietHours, inherited bool) {
	trimmed := bytes.TrimSpace(override)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var h CheckinQuietHours
		if err := json.Unmarshal(trimmed, &h); err == nil {
			return h, false
		}
	}
	if wsDefault != nil && wsDefault.Enabled && wsDefault.Valid() {
		return *wsDefault, true
	}
	return CheckinQuietHours{}, false
}

// NextAutopilotRunAtUTC computes the next effective run time strictly after
// `after` for a schedule trigger under `quietHours`. Any cron occurrence that
// lands inside quiet hours is deferred to the end of that quiet window
// (`quietHours.Next(occ)`) rather than dropped, matching the scheduler's
// dispatch deferral rule.
func NextAutopilotRunAtUTC(cronExpr, timezone string, after time.Time, quietHours CheckinQuietHours) (time.Time, error) {
	occ, err := NextOccurrenceAfterUTC(cronExpr, timezone, after)
	if err != nil || occ.IsZero() {
		return occ, err
	}
	if !quietHours.Enabled {
		return occ, nil
	}
	return quietHours.Next(occ), nil
}
