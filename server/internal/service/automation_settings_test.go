package service

import (
	"strings"
	"testing"
	"time"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

func TestParseWorkspaceAutomationSettingsDefaults(t *testing.T) {
	s := ParseWorkspaceAutomationSettings(nil)
	if s.QuietHours != nil {
		t.Fatalf("expected nil default quiet hours, got %+v", s.QuietHours)
	}
	if !s.SilentOnSelfHandled || !s.CheckinDedupeInbox || !s.ExternalChannelSilence {
		t.Fatalf("expected all silence guardrails default true, got %+v", s)
	}
}

func TestParseWorkspaceAutomationSettingsCustom(t *testing.T) {
	raw := []byte(`{
		"automation_quiet_hours": {"enabled": true, "start": "23:00", "end": "08:00", "timezone": "Asia/Shanghai"},
		"automation_silent_on_self_handled": false,
		"automation_checkin_dedupe_inbox": false,
		"automation_external_channel_silence": true
	}`)
	s := ParseWorkspaceAutomationSettings(raw)
	if s.QuietHours == nil || !s.QuietHours.Enabled || s.QuietHours.Start != "23:00" || s.QuietHours.End != "08:00" || s.QuietHours.Timezone != "Asia/Shanghai" {
		t.Fatalf("unexpected quiet hours: %+v", s.QuietHours)
	}
	if s.SilentOnSelfHandled {
		t.Fatalf("expected SilentOnSelfHandled=false")
	}
	if s.CheckinDedupeInbox {
		t.Fatalf("expected CheckinDedupeInbox=false")
	}
	if !s.ExternalChannelSilence {
		t.Fatalf("expected ExternalChannelSilence=true")
	}
}

func TestValidateWorkspaceAutomationSettings(t *testing.T) {
	if err := ValidateWorkspaceAutomationSettings(map[string]any{
		WorkspaceSettingAutomationQuietHours: map[string]any{
			"enabled":  true,
			"start":    "23:00",
			"end":      "08:00",
			"timezone": "Asia/Shanghai",
		},
		WorkspaceSettingAutomationSilentOnSelfHandled: true,
	}); err != nil {
		t.Fatalf("expected valid settings, got error: %v", err)
	}

	// Equal start/end must fail.
	if err := ValidateWorkspaceAutomationSettings(map[string]any{
		WorkspaceSettingAutomationQuietHours: map[string]any{
			"enabled":  true,
			"start":    "23:00",
			"end":      "23:00",
			"timezone": "Asia/Shanghai",
		},
	}); err == nil {
		t.Fatalf("expected invalid equal start/end to fail")
	}

	// Non-bool toggle must fail.
	if err := ValidateWorkspaceAutomationSettings(map[string]any{
		WorkspaceSettingAutomationCheckinDedupeInbox: "yes",
	}); err == nil {
		t.Fatalf("expected non-bool toggle to fail")
	}
}

func TestResolveEffectiveQuietHours(t *testing.T) {
	wsDefault := &CheckinQuietHours{
		Enabled:  true,
		Start:    "23:00",
		End:      "08:00",
		Timezone: "Asia/Shanghai",
	}

	// Nil override inherits workspace default.
	eff, inherited := ResolveEffectiveQuietHours(nil, wsDefault)
	if !inherited || !eff.Enabled || eff.Start != "23:00" {
		t.Fatalf("expected workspace inheritance, got eff=%+v inherited=%v", eff, inherited)
	}

	// Explicit disabled override wins over workspace default (24/7 opt-out).
	eff, inherited = ResolveEffectiveQuietHours([]byte(`{"enabled":false,"start":"23:00","end":"08:00","timezone":"Asia/Shanghai"}`), wsDefault)
	if inherited || eff.Enabled {
		t.Fatalf("expected explicit disabled override, got eff=%+v inherited=%v", eff, inherited)
	}

	// Explicit custom window overrides workspace default.
	eff, inherited = ResolveEffectiveQuietHours([]byte(`{"enabled":true,"start":"22:00","end":"09:00","timezone":"America/Los_Angeles"}`), wsDefault)
	if inherited || !eff.Enabled || eff.Start != "22:00" || eff.Timezone != "America/Los_Angeles" {
		t.Fatalf("expected custom override, got eff=%+v inherited=%v", eff, inherited)
	}
}

func TestBuildProjectCheckinPromptIncludesInboxDedupe(t *testing.T) {
	proj := db.Project{
		ID:    dbid.NewV7(),
		Title: "Multica 1.0",
	}
	prompt := buildProjectCheckinPrompt(proj, projectCheckinChangeSummary{
		ChangedIssues:      []string{"MUL-11927 (done): Hover nav"},
		InboxNeedsMeIssues: []string{"MUL-11929", "MUL-11930"},
		HasAnyChange:       true,
	}, time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC))

	if !strings.Contains(prompt, "MUL-11929, MUL-11930") {
		t.Fatalf("expected Inbox Needs me issues in prompt, got:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Do NOT repeat pending decision/review items already listed in the user's Inbox") {
		t.Fatalf("expected Inbox dedupe guardrail instruction in prompt, got:\n%s", prompt)
	}
}

func TestWorkspaceReviewTimeoutSettings(t *testing.T) {
	propID := "11111111-1111-1111-1111-111111111111"
	raw := []byte(`{
		"automation_review_timeout_hours": 24,
		"automation_reviewer_property_id": "11111111-1111-1111-1111-111111111111"
	}`)
	s := ParseWorkspaceAutomationSettings(raw)
	if s.ReviewTimeoutHours == nil || *s.ReviewTimeoutHours != 24 || s.ReviewerPropertyID != propID {
		t.Fatalf("unexpected review timeout settings: %+v", s)
	}

	// Unset or zero disables the timeout while keeping the raw config compatible.
	for _, raw := range []string{`{}`, `{"automation_review_timeout_hours":0}`} {
		s := ParseWorkspaceAutomationSettings([]byte(raw))
		if s.ReviewTimeoutHours != nil {
			t.Fatalf("disabled settings parsed as enabled: %+v", s)
		}
	}
	if err := ValidateWorkspaceAutomationSettings(map[string]any{
		WorkspaceSettingReviewTimeoutHours: 0,
	}); err != nil {
		t.Fatalf("zero timeout with no property should disable: %v", err)
	}

	if err := ValidateWorkspaceAutomationSettings(map[string]any{
		WorkspaceSettingReviewTimeoutHours: 12,
		WorkspaceSettingReviewerPropertyID: propID,
	}); err != nil {
		t.Fatalf("expected valid review timeout settings: %v", err)
	}

	// A positive timeout without a reviewer property cannot opt in.
	if err := ValidateWorkspaceAutomationSettings(map[string]any{
		WorkspaceSettingReviewTimeoutHours: 12,
	}); err == nil {
		t.Fatal("expected timeout without reviewer property to fail")
	}
	for _, value := range []any{-1, "12", true, MaxReviewTimeoutHours + 1} {
		if err := ValidateWorkspaceAutomationSettings(map[string]any{
			WorkspaceSettingReviewTimeoutHours: value,
			WorkspaceSettingReviewerPropertyID: propID,
		}); err == nil {
			t.Fatalf("expected invalid timeout %v to fail", value)
		}
	}
	for _, value := range []any{"not-a-uuid", 12} {
		if err := ValidateWorkspaceAutomationSettings(map[string]any{
			WorkspaceSettingReviewTimeoutHours: 12,
			WorkspaceSettingReviewerPropertyID: value,
		}); err == nil {
			t.Fatalf("expected invalid reviewer property %v to fail", value)
		}
	}
}
