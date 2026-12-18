package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
)

// Alerts and notification channels (ADR 0020). An alert about a project or
// service is its org's, for its members; channels are an org's, for its
// admins. With platform=true, the platform's alerts and channels, for
// operators (ADR 0062).

// ChannelPath addresses an alert channel.
type ChannelPath struct {
	Channel string `path:"channel" doc:"Channel name"`
}

const channelPathT = Prefix + "/alerts/channels/{channel}"

// PlatformQuery picks the platform's alerts or channels instead of the
// org's.
type PlatformQuery struct {
	Platform bool `query:"platform" doc:"The platform's alerts or channels (servers, Dock itself) instead of the organization's. Operators only."`
}

// ChannelInput addresses a channel of the org or the platform.
type ChannelInput struct {
	ChannelPath
	PlatformQuery
}

func registerAlerts(s *Server, a huma.API) {
	tags := []string{"alerts"}
	authed(s, a, huma.Operation{
		OperationID: "list-alerts", Method: http.MethodGet, Path: Prefix + "/alerts",
		Summary: "List alerts", Tags: tags,
		Description: "The organization's open alerts (its projects and services), critical first, then newest first; with platform, the platform's (servers, Dock itself), for operators. With all, every alert including resolved ones, newest first and paged with before; with resolved_since, those resolved since then. Live changes arrive as `alert` events.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		PlatformQuery
		All           bool      `query:"all" doc:"Include resolved alerts"`
		ResolvedSince time.Time `query:"resolved_since" doc:"Only alerts resolved at or after this time (RFC 3339), newest first and paged like all"`
		Before        int64     `query:"before" doc:"With all or resolved_since: only alerts with a smaller ID (paging)"`
		Limit         int       `query:"limit" default:"100" minimum:"1" maximum:"500" doc:"With all or resolved_since: how many"`
	}) (*out[[]apitypes.Alert], error) {
		if !in.ResolvedSince.IsZero() {
			return reply(s.core.ListResolvedAlerts(ctx, actor, in.Platform, in.ResolvedSince, in.Limit, in.Before))
		}
		return reply(s.core.ListAlerts(ctx, actor, in.Platform, in.All, in.Limit, in.Before))
	})
	authed(s, a, huma.Operation{
		OperationID: "resolve-alert", Method: http.MethodPost, Path: Prefix + "/alerts/{id}/resolve",
		Summary: "Resolve an alert", Tags: tags,
		Description: "Closes an open alert by hand, for one whose condition won't clear by itself. If the condition is still there, a new alert opens. An organization's alert needs deploy there; a platform alert an operator.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ID int64 `path:"id"`
	}) (*out[apitypes.Alert], error) {
		return reply(s.core.ResolveAlert(ctx, actor, in.ID))
	})

	authed(s, a, huma.Operation{
		OperationID: "list-alert-channels", Method: http.MethodGet, Path: Prefix + "/alerts/channels",
		Summary: "List alert channels", Tags: tags,
		Description: "Where the organization's alerts are sent (with platform, the platform's), with each channel's last delivery and last failure. URLs, signing secrets and SMTP passwords are never returned. Organization admins; operators for the platform's.",
	}, func(ctx context.Context, actor core.Actor, in *PlatformQuery) (*out[[]apitypes.AlertChannel], error) {
		return reply(s.core.ListAlertChannels(ctx, actor, in.Platform))
	})
	authed(s, a, huma.Operation{
		OperationID: "create-alert-channel", Method: http.MethodPost, Path: Prefix + "/alerts/channels",
		Summary: "Add an alert channel", Tags: tags, DefaultStatus: http.StatusCreated,
		Description: "A webhook (JSON, signed with HMAC-SHA256 in the Dock-Signature header), a Slack-compatible incoming webhook, a Discord webhook, Pushover (a user or group key and an application token), Telegram (a bot's token and a chat), ntfy (a topic's URL and an optional access token), email over SMTP, or the members' phones (Dock's app), for the organization's alerts (with platform, the platform's). A webhook's generated signing secret is returned once. Organization admins; operators for the platform's.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		PlatformQuery
		Body apitypes.CreateAlertChannelRequest
	}) (*out[apitypes.CreatedAlertChannel], error) {
		return reply(s.core.CreateAlertChannel(ctx, actor, in.Platform, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "remove-alert-channel", Method: http.MethodDelete, Path: channelPathT,
		Summary: "Remove an alert channel", Tags: tags, DefaultStatus: http.StatusNoContent,
		Description: "Organization admins; operators for the platform's.",
	}, func(ctx context.Context, actor core.Actor, in *ChannelInput) (*struct{}, error) {
		return nil, s.core.RemoveAlertChannel(ctx, actor, in.Platform, in.Channel)
	})
	authed(s, a, huma.Operation{
		OperationID: "set-alert-channel", Method: http.MethodPatch, Path: channelPathT,
		Summary: "Change an alert channel", Tags: tags,
		Description: "Changes whether the channel sends error alerts: new, back and spiking errors. Organization admins; operators for the platform's.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ChannelInput
		Body apitypes.SetAlertChannelRequest
	}) (*out[apitypes.AlertChannel], error) {
		return reply(s.core.SetAlertChannel(ctx, actor, in.Platform, in.Channel, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "test-alert-channel", Method: http.MethodPost, Path: channelPathT + "/test",
		Summary: "Send a test alert", Tags: tags,
		Description: "Sends a test notification once, without retries, and says whether it went through. Organization admins; operators for the platform's.",
	}, func(ctx context.Context, actor core.Actor, in *ChannelInput) (*out[apitypes.AlertChannelTest], error) {
		return reply(s.core.TestAlertChannel(ctx, actor, in.Platform, in.Channel))
	})
	authed(s, a, huma.Operation{
		OperationID: "register-phone", Method: http.MethodPut, Path: Prefix + "/me/phone",
		Summary: "Register this phone for pushes", Tags: tags, DefaultStatus: http.StatusNoContent,
		Description: "Dock's app registers the phone holding the token in use, with its Expo push token, for the organization's phone channels: they push the alerts its person sees, a title and one line each. Registering again replaces it; revoking the token ends it. The organization's first phone adds a phone channel named phones. Tokens of a person only.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Body apitypes.RegisterPhoneRequest
	}) (*struct{}, error) {
		return nil, s.core.RegisterPhone(ctx, actor, in.Body)
	})
	authed(s, a, huma.Operation{
		OperationID: "unregister-phone", Method: http.MethodDelete, Path: Prefix + "/me/phone",
		Summary: "Stop pushes to this phone", Tags: tags, DefaultStatus: http.StatusNoContent,
		Description: "Removes the phone the token in use registered in the organization. Tokens of a person only.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*struct{}, error) {
		return nil, s.core.UnregisterPhone(ctx, actor)
	})
}
