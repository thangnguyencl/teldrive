package services

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tgdrive/teldrive/internal/api"
)

// handleBackupExportRaw writes the .tar.gz bundle to the HTTP response.
func (s *rawService) BackupExport(ctx context.Context, req api.OptBackupExportRequest, w http.ResponseWriter) error {
	includeSecrets := false
	includeDBDump := false
	if req.IsSet() {
		includeSecrets = req.Value.IncludeSecrets.Value
		includeDBDump = req.Value.IncludeDbDump.Value
	}
	bundle, err := s.api.BackupExportWithOptions(ctx, includeSecrets, includeDBDump)
	if err != nil {
		return err
	}
	filename := fmt.Sprintf("teldrive-backup-%s.tar.gz", time.Now().UTC().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(bundle)))
	// The bundle is already gzip-compressed by us; never let an intermediary
	// add Content-Encoding: gzip (which would cause double decompression and a
	// wrong "null" entry in some file managers).
	w.Header().Del("Content-Encoding")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, err = w.Write(bundle)
	return err
}

// BackupPreview implements the preview endpoint (reads the uploaded bundle).
func (a *apiService) BackupPreview(ctx context.Context, req *api.BackupPreviewReqWithContentType) (*api.BackupPreview, error) {
	preview, err := a.BackupPreviewFromReader(ctx, req.Content.Data)
	if err != nil {
		return nil, err
	}
	return toAPIBackupPreview(preview), nil
}

// BackupImport implements the restore endpoint.
func (a *apiService) BackupImport(ctx context.Context, req *api.BackupImportReqWithContentType, params api.BackupImportParams) (*api.BackupImportReport, error) {
	restoreDB := false
	if v, ok := params.XRestoreDB.Get(); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			restoreDB = true
		}
	}
	ctx = context.WithValue(ctx, restoreDBDumpKey{}, restoreDB)
	report, err := a.BackupRestore(ctx, req.Content.Data)
	if err != nil {
		return nil, err
	}
	return toAPIBackupReport(report), nil
}

func toAPIBackupReport(r *BackupImportReport) *api.BackupImportReport {
	out := &api.BackupImportReport{
		FolderCount:    r.FolderCount,
		FileCount:      r.FileCount,
		TotalSize:      r.TotalSize,
		ChannelIds:     r.ChannelIDs,
		RemappedUserID: r.RemappedUserID,
	}
	if out.ChannelIds == nil {
		out.ChannelIds = []int64{}
	}
	if r.SourceUserID != 0 {
		out.SourceUserID.SetTo(r.SourceUserID)
	}
	if len(r.Warnings) > 0 {
		out.Warnings = r.Warnings
	}
	if len(r.MissingChannels) > 0 {
		out.MissingChannels = r.MissingChannels
	}
	if r.DBRestored {
		out.DbRestored.SetTo(true)
	}
	if r.DBMessage != "" {
		out.DbMessage.SetTo(r.DBMessage)
	}
	return out
}

func toAPIBackupPreview(p *BackupPreview) *api.BackupPreview {
	out := &api.BackupPreview{
		Manifest: api.BundleManifest{
			SchemaVersion:   p.Manifest.SchemaVersion,
			ExportedAt:      p.Manifest.ExportedAt,
			ChannelIds:      p.Manifest.ChannelIDs,
			IncludesSecrets: p.Manifest.IncludesSecrets,
		},
		Compatible:         p.Compatible,
		FolderCount:        p.FolderCount,
		FileCount:          p.FileCount,
		TotalSize:          p.TotalSize,
		TargetUserID:       p.TargetUserID,
		ChannelIds:         p.ChannelIDs,
		HasTelegramSession: p.HasTelegramSession,
	}
	if out.Manifest.ChannelIds == nil {
		out.Manifest.ChannelIds = []int64{}
	}
	if out.ChannelIds == nil {
		out.ChannelIds = []int64{}
	}
	if p.Manifest.AppVersion != "" {
		out.Manifest.AppVersion.SetTo(p.Manifest.AppVersion)
	}
	if p.Message != "" {
		out.Message.SetTo(p.Message)
	}
	if p.SourceUserID != 0 {
		out.SourceUserID.SetTo(p.SourceUserID)
	}
	if p.SourceUserName != "" {
		out.SourceUserName.SetTo(p.SourceUserName)
	}
	if p.HasDBDump {
		out.HasDbDump.SetTo(true)
	}
	if p.DBDumpSizeBytes > 0 {
		out.DbDumpSizeBytes.SetTo(p.DBDumpSizeBytes)
	}
	if len(p.Warnings) > 0 {
		out.Warnings = p.Warnings
	}
	for _, c := range p.ChannelAccess {
		ca := api.ChannelAccess{
			ChannelID:  c.ChannelID,
			Accessible: c.Accessible,
		}
		if c.ChannelName != "" {
			ca.ChannelName.SetTo(c.ChannelName)
		}
		if c.Error != "" {
			ca.Error.SetTo(c.Error)
		}
		out.ChannelAccess = append(out.ChannelAccess, ca)
	}
	return out
}
