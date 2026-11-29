package api

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/NordTempo/tempoDock/internal/apitypes"
	"github.com/NordTempo/tempoDock/internal/core"
	"github.com/NordTempo/tempoDock/internal/sbom"
)

// registerScans adds image vulnerability scanning (ADR 0074): the org's
// images, one image, a service's live image, its SBOM, a rescan, a check
// for a newer image and automatic updates, and the operators' switch.
func registerScans(s *Server, a huma.API) {
	orgPath := Prefix + "/org"
	tags := []string{"images"}
	authed(s, a, huma.Operation{
		OperationID: "list-images", Method: http.MethodGet, Path: orgPath + "/images",
		Summary: "List images in use", Tags: tags,
		Description: "Every image the organization's live releases run, one row per image however many services run it, worst first, with its vulnerability scan. Scans run on builders once no build or deploy has run for a minute. Scope: read.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Production bool `query:"production" doc:"Only images in production environments"`
	}) (*out[apitypes.ImageList], error) {
		return reply(s.core.ListImages(ctx, actor, in.Production))
	})
	authed(s, a, huma.Operation{
		OperationID: "get-image", Method: http.MethodGet, Path: orgPath + "/images/{id}",
		Summary: "Get an image", Tags: tags,
		Description: "One image: the releases that run it, its scan, its findings grouped by what fixes them, and all of them worst first. Scope: read.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ID int64 `path:"id" minimum:"1"`
	}) (*out[apitypes.ImageDetail], error) {
		return reply(s.core.GetImage(ctx, actor, in.ID))
	})
	authed(s, a, huma.Operation{
		OperationID: "list-vulnerabilities", Method: http.MethodGet, Path: orgPath + "/vulnerabilities",
		Summary: "List vulnerabilities in live releases", Tags: tags,
		Description: "Findings at or above a severity in the organization's live releases, worst first, with where they run and the version that fixes them, and the live services not scanned yet. Scope: read.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Production bool                  `query:"production" doc:"Only production environments"`
		Min        apitypes.VulnSeverity `query:"min" default:"high" enum:"critical,high,medium,low,negligible,unknown"`
	}) (*out[apitypes.OrgFindings], error) {
		return reply(s.core.OrgFindings(ctx, actor, in.Production, in.Min))
	})
	authed(s, a, huma.Operation{
		OperationID: "get-service-vulnerabilities", Method: http.MethodGet, Path: servicePathT + "/vulnerabilities",
		Summary: "Get a service's vulnerabilities", Tags: tags,
		Description: "The scan of the image the service's live release (or release N) runs, with its findings. 404 until it is scanned. Scope: read.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Release int64 `query:"release" minimum:"0" doc:"Release number; default the live one"`
	}) (*out[apitypes.ImageDetail], error) {
		return reply(s.core.ServiceVulnerabilities(ctx, actor, in.ref(), in.Release))
	})
	authed(s, a, huma.Operation{
		OperationID: "scan-service", Method: http.MethodPost, Path: servicePathT + "/scan",
		Summary: "Scan a service's image again", Tags: tags, DefaultStatus: http.StatusAccepted,
		Description: "Queues the image of the live release (or release N) for a scan: against the current vulnerability database, from its SBOM when it has one. It still waits until no build or deploy has run for a minute. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.ScanRequest
	}) (*out[apitypes.ImageScan], error) {
		return reply(s.core.ScanService(ctx, actor, in.ref(), in.Body.Release))
	})
	authed(s, a, huma.Operation{
		OperationID: "check-service-image", Method: http.MethodPost, Path: servicePathT + "/image-check",
		Summary: "Check for a newer image", Tags: tags,
		Description: "Asks the registry now what the tag the live image follows points at (the image's own tag when it was deployed by tag, else the base image it was built on), instead of waiting for the daily check, and returns the image's scan with the answer in base. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *ServicePath) (*out[apitypes.ImageScan], error) {
		return reply(s.core.CheckImageTag(ctx, actor, in.ref()))
	})
	authed(s, a, huma.Operation{
		OperationID: "set-service-auto-update", Method: http.MethodPut, Path: servicePathT + "/auto-update",
		Summary: "Turn automatic image updates on or off", Tags: tags,
		Description: "For a service deployed by tag: after the daily check sees the tag point at a newer image, Dock snapshots the service's volumes and deploys that image by digest. A release that doesn't come up leaves the previous one serving. Applies immediately: never staged, never a release. Scope: deploy.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Body apitypes.AutoUpdateRequest
	}) (*out[apitypes.Service], error) {
		return reply(s.core.SetAutoUpdate(ctx, actor, in.ref(), in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "get-service-sbom", Method: http.MethodGet, Path: servicePathT + "/sbom",
		Summary: "Download a service's SBOM", Tags: tags,
		Description: "The software bill of materials of the live release's image (or release N's), gzipped: Syft's JSON as Syft made it, or converted to CycloneDX 1.6 or SPDX 2.3 JSON. Scope: read.",
		Responses: map[string]*huma.Response{"200": {
			Description: "SBOM",
			Content:     map[string]*huma.MediaType{"application/gzip": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}}},
		}},
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ServicePath
		Release int64  `query:"release" minimum:"0" doc:"Release number; default the live one"`
		Format  string `query:"format" default:"syft-json" enum:"syft-json,cyclonedx-json,spdx-json"`
	}) (*huma.StreamResponse, error) {
		exp, err := s.core.ExportSBOM(ctx, actor, in.ref(), in.Release, sbom.Format(in.Format))
		if err != nil {
			return nil, err
		}
		return &huma.StreamResponse{Body: func(hctx huma.Context) {
			hctx.SetHeader("Content-Type", "application/gzip")
			hctx.SetHeader("Content-Disposition", fmt.Sprintf("attachment; filename=%q", exp.Name))
			hctx.SetStatus(http.StatusOK)
			// Headers are sent: a failure midway can only cut the stream,
			// which the gzip trailer missing makes plain to the reader.
			_ = exp.Write(hctx.BodyWriter())
		}}, nil
	})
	authed(s, a, huma.Operation{
		OperationID: "list-vulnerability-ignores", Method: http.MethodGet, Path: orgPath + "/vulnerabilities/ignores",
		Summary: "List vulnerability ignores", Tags: tags,
		Description: "Every ignore of the organization, newest first: the vulnerability, the package, where it applies, why, until when and who made it. Expired ones stay listed for 30 days. Scope: read.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[apitypes.VulnIgnores], error) {
		return reply(s.core.ListVulnIgnores(ctx, actor))
	})
	authed(s, a, huma.Operation{
		OperationID: "ignore-vulnerability", Method: http.MethodPost, Path: orgPath + "/vulnerabilities/ignores",
		Summary: "Ignore a vulnerability", Tags: tags,
		Description: "Leaves a vulnerability out of counts, the overview, the Images page and alerts in a service (deploy on its environment), a project (deploy on the project) or the organization (admin), for 1 to 365 days (90 by default), or always (admins). Its findings stay listed, as ignored. Ignoring the same one in the same place again replaces the reason and expiry.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Body apitypes.IgnoreVulnRequest
	}) (*out[apitypes.VulnIgnore], error) {
		return reply(s.core.IgnoreVulnerability(ctx, actor, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "remove-vulnerability-ignore", Method: http.MethodDelete, Path: orgPath + "/vulnerabilities/ignores/{id}",
		Summary: "Stop ignoring a vulnerability", Tags: tags, DefaultStatus: http.StatusNoContent,
		Description: "Its findings count again. Takes what making the ignore took.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		ID int64 `path:"id" minimum:"1"`
	}) (*struct{}, error) {
		return nil, s.core.RemoveVulnIgnore(ctx, actor, in.ID)
	})
	authed(s, a, huma.Operation{
		OperationID: "get-vulnerability-alerts", Method: http.MethodGet, Path: Prefix + "/alerts/vulnerabilities",
		Summary: "Get the vulnerability alert setting", Tags: []string{"alerts"},
		Description: "Which new vulnerabilities in live images alert: critical, high (and critical), or off; and whether the organization has an alert channel (without one, alerts only reach the Inbox). Scope: read.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[apitypes.VulnAlertStatus], error) {
		return reply(s.core.VulnAlertSetting(ctx, actor))
	})
	authed(s, a, huma.Operation{
		OperationID: "set-vulnerability-alerts", Method: http.MethodPut, Path: Prefix + "/alerts/vulnerabilities",
		Summary: "Set the vulnerability alert setting", Tags: []string{"alerts"},
		Description: "An alert when a live release gets a vulnerability at least this bad that it didn't have: one per service, critical when CISA lists it as exploited, resolved once the live image no longer has it or it is ignored. Organization admins.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Body apitypes.VulnAlertSettings
	}) (*out[apitypes.VulnAlertSettings], error) {
		return reply(s.core.SetVulnAlerts(ctx, actor, in.Body))
	})

	tags = []string{"console"}
	authed(s, a, huma.Operation{
		OperationID: "list-features", Method: http.MethodGet, Path: Prefix + "/features",
		Summary: "List the optional features and what they take", Tags: tags,
		Description: "Image scanning, Dock Analytics and tracing: whether each is on, the servers it runs on, its memory now and at most, and its data on disk (ADR 0101). Memory comes from the last statistics sample and disk from each server's last disk reading; a server never read is read in the background and its numbers come with the next request. Operators only.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[apitypes.Features], error) {
		return reply(s.core.Features(ctx, actor))
	})
	authed(s, a, huma.Operation{
		OperationID: "get-scanning", Method: http.MethodGet, Path: Prefix + "/scanning",
		Summary: "Describe image scanning", Tags: tags,
		Description: "Whether image scanning is on, scans by state, and each builder's vulnerability database. Operators only.",
	}, func(ctx context.Context, actor core.Actor, _ *struct{}) (*out[apitypes.ScanningStatus], error) {
		return reply(s.core.ScanningStatus(ctx, actor))
	})
	authed(s, a, huma.Operation{
		OperationID: "set-scanning", Method: http.MethodPut, Path: Prefix + "/scanning",
		Summary: "Turn image scanning on or off", Tags: tags,
		Description: "Off stops a running scan at once and starts none; findings already made stay. With remove_database, off also removes every builder's vulnerability database (3.4 GB each), which turning it on downloads again (ADR 0101). Operators only.",
	}, func(ctx context.Context, actor core.Actor, in *struct {
		Body apitypes.ScanningSettings
	}) (*out[apitypes.ScanningStatus], error) {
		return reply(s.core.SetScanning(ctx, actor, in.Body))
	})
	authed(s, a, huma.Operation{
		OperationID: "import-scan-database", Method: http.MethodPut, Path: Prefix + "/scanning/database",
		// The upload streams; it can't run again from JSON.
		Metadata: map[string]any{"replay": false},
		Summary:  "Import a vulnerability database", Tags: tags,
		Description: "For installs without internet access: upload a Grype database archive (as `grype db list` lists them, about 200 MB). " +
			"Every builder imports it at the next quiet minute, and live images are matched again. With `[scan] offline` builders never download one. Operators only.",
		RequestBody: &huma.RequestBody{
			Required: true,
			Content:  map[string]*huma.MediaType{"application/octet-stream": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}}},
		},
	}, func(ctx context.Context, actor core.Actor, in *uploadInput) (*out[apitypes.ScanningStatus], error) {
		return reply(s.core.ImportScanDatabase(ctx, actor, in.body))
	})
}

// uploadInput keeps the raw request body for a handler that streams it
// (Huma reads no body for inputs without a Body field).
type uploadInput struct{ body io.Reader }

// Resolve captures the raw request body.
func (in *uploadInput) Resolve(ctx huma.Context) []error {
	in.body = ctx.BodyReader()
	return nil
}
