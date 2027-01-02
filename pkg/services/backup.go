package services

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tgdrive/teldrive/internal/auth"
	jetmodel "github.com/tgdrive/teldrive/internal/database/jet/gen/model"
	dbtypes "github.com/tgdrive/teldrive/internal/database/types"
	"github.com/tgdrive/teldrive/internal/utils"
	"github.com/tgdrive/teldrive/internal/version"
	"github.com/tgdrive/teldrive/pkg/constants"
	"github.com/tgdrive/teldrive/pkg/repositories"
)

// Names of the members stored inside the backup bundle.
const (
	bundleManifestName = "manifest.json"
	bundleMetadataName = "metadata.json"
	bundleConfigNote   = "CONFIG_README.txt"
	bundleDBDumpName   = "postgres.dump"
)

const bundleConfigNoteBody = `Teldrive backup bundle
=======================

Cấu trúc gói sao lưu (backup .tar.gz):
  manifest.json      schema_version, exported_at, channel_ids
  metadata.json      cây thư mục, metadata tệp, parts/message_id trên Telegram,
                     kênh và tổng dung lượng (KHÔNG chứa password_hash)
  CONFIG_README.txt  tệp ghi chú này
  postgres.dump      (tùy chọn) dump SQL đầy đủ của CSDL PostgreSQL (pg_dump)

Chế độ xuất:
  - "Chỉ metadata" (mặc định): chỉ gồm manifest.json, metadata.json,
    CONFIG_README.txt. Không chứa users/password_hash, bots, kv, sessions,
    file_shares, events, uploads, scan_tasks hay các bảng/cột khác.
  - "Đầy đủ gồm DB dump": thêm postgres.dump — file SQL do pg_dump tạo, chứa
    đầy đủ dữ liệu các bảng (users + password_hash, files + topic_id,
    channels, uploads, bots, kv, file_shares, events, scan_tasks, ...).
    Dung lượng gói sẽ lớn hơn đáng kể tùy kích thước CSDL.

Khôi phục trên bản cài mới:
  1. Chuẩn bị máy đích:
       - Cùng hoặc mới hơn schema_version trong manifest.json.
       - Đăng nhập bằng tài khoản quản trị được phép sở hữu dữ liệu.
       - Tài khoản Telegram của phiên đăng nhập phải là thành viên
         (có quyền đọc/gửi) của mọi kênh trong manifest.json -> channel_ids.
  2. Chép các giá trị cấu hình bên dưới (thay placeholder) vào config.toml.
  3. Mở Cài đặt -> Sao lưu, tải gói lên, xem trước rồi bấm Khôi phục.
       - Nếu gói có postgres.dump: có thể chọn "Khôi phục kèm DB dump"
         (gửi header X-Restore-DB: 1) để nạp lại toàn bộ CSDL trước, rồi áp
         metadata lên trên. Không chọn thì chỉ metadata được áp dụng.
       - Dump được nạp bằng psql (ON_ERROR_STOP=1) vào CSDL hiện tại.

Ghi chú:
  - Mật khẩu CSDL và secret KHÔNG nằm trong gói metadata; nếu xuất với
    include_secrets=true chỉ có jwt.secret và tg.uploads.encryption-key.
  - parts tham chiếu message id trong các kênh đã liệt kê; thiếu quyền kênh
    thì tệp vẫn khôi phục nhưng tải sẽ lỗi cho đến khi cấp quyền.
  - postgres.dump có thể khôi phục thủ công: psql "$DATABASE_URL" -f postgres.dump
`

// bundleConfigTemplate is written to config.template.toml inside the bundle.
// When includeSecrets is enabled, the values of the sensitive fields are
// filled from the running configuration; otherwise placeholders are used.
type bundleConfigTemplate struct {
	JWT         bundleConfigJWT     `toml:"jwt"`
	TGUploads   bundleConfigUploads `toml:"tg.uploads"`
	Encryption  string              `toml:"tg.uploads.encryption_key"`
	Placeholder bool                `toml:"-"`
}

type bundleConfigJWT struct {
	Secret string `toml:"secret"`
}

type bundleConfigUploads struct {
	EncryptionKey string `toml:"encryption-key"`
}

func (a *apiService) buildConfigTemplate(includeSecrets bool) string {
	secret := "<set-on-target>"
	encKey := "<set-on-target>"
	if includeSecrets {
		secret = a.cnf.JWT.Secret
		encKey = a.cnf.TG.Uploads.EncryptionKey
	}
	keyComment := "# sensitive values are redacted; set them on the target"
	if includeSecrets {
		keyComment = "# sensitive values included because include_secrets=true"
	}
	return fmt.Sprintf(`# %s
#
# Teldrive configuration values that must match between the source and the
# target installation for restored files to be downloadable.
# Copy the needed values into the target config.toml (or env vars).

[jwt]
# JWT signing secret: must differ per installation; only needed if you copy
# the sessions table as well. Restores create a new session anyway.
secret = %q

[tg.uploads]
# Required to decrypt uploaded file content if files were encrypted.
encryption-key = %q
`, keyComment, secret, encKey)
}

// BackupManifest is the export manifest.
func (a *apiService) BackupExport(ctx context.Context, includeSecrets bool) ([]byte, error) {
	return a.BackupExportWithOptions(ctx, includeSecrets, false)
}

// BackupExportWithOptions builds the .tar.gz bundle. When includeDBDump is
// true an additional "postgres.dump" member with a plain SQL pg_dump of the
// configured database is appended (requires the pg_dump binary in PATH).
func (a *apiService) BackupExportWithOptions(ctx context.Context, includeSecrets, includeDBDump bool) ([]byte, error) {
	userID := auth.User(ctx)
	if userID == 0 {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("not authenticated")}
	}

	files, err := a.repo.Files.ListAllActiveByUser(ctx, userID)
	if err != nil {
		return nil, &apiError{err: err}
	}

	user, userErr := a.repo.Users.GetByID(ctx, userID)
	if userErr != nil && !errors.Is(userErr, repositories.ErrNotFound) {
		return nil, &apiError{err: userErr}
	}

	channels, err := a.repo.Channels.GetByUserID(ctx, userID)
	if err != nil {
		return nil, &apiError{err: err}
	}

	// Collect files and derive the folder chain. The root folder (name "root",
	// no parent) is the drive root and is included as an entry.
	entries, channelIDs, folderCount, fileCount, totalSize := buildBundleEntries(files)

	manifest := BundleManifest{
		SchemaVersion:   BundleFormatVersion,
		ExportedAt:      time.Now().UTC(),
		ChannelIDs:      channelIDs,
		AppVersion:      version.Version,
		IncludesSecrets: includeSecrets,
	}
	if len(manifest.ChannelIDs) == 0 {
		manifest.ChannelIDs = []int64{}
	}

	bundleChannels := make([]BundleChannel, 0, len(channels))
	seen := make(map[int64]struct{}, len(channels))
	for _, ch := range channels {
		if _, ok := seen[ch.ChannelID]; ok {
			continue
		}
		seen[ch.ChannelID] = struct{}{}
		bundleChannels = append(bundleChannels, BundleChannel{
			ChannelID:   ch.ChannelID,
			ChannelName: ch.ChannelName,
		})
	}
	// Ensure every channel id referenced by a file is also listed.
	for _, id := range channelIDs {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			bundleChannels = append(bundleChannels, BundleChannel{ChannelID: id})
		}
	}
	sort.Slice(bundleChannels, func(i, j int) bool { return bundleChannels[i].ChannelID < bundleChannels[j].ChannelID })

	metadata := BundleMetadata{
		SchemaVersion: BundleFormatVersion,
		ExportedAt:    manifest.ExportedAt,
		Tree:          buildTree(entries),
		Files:         entries,
		Channels:      bundleChannels,
		UserID:        userID,
	}
	if user != nil {
		metadata.UserName = user.UserName
	}
	metadata.FolderCount = folderCount
	metadata.FileCount = fileCount
	metadata.TotalSize = totalSize

	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, &apiError{err: err}
	}
	metadataBytes, err := json.MarshalIndent(metadata, "", "  ")
	if err != nil {
		return nil, &apiError{err: err}
	}

	buf := &bytes.Buffer{}
	gz := gzip.NewWriter(buf)
	tw := tar.NewWriter(gz)

	members := []struct {
		name string
		data []byte
	}{
		{bundleManifestName, manifestBytes},
		{bundleMetadataName, metadataBytes},
		{bundleConfigNote, []byte(bundleConfigNoteBody + "\n" + a.buildConfigTemplate(includeSecrets))},
	}
	if includeDBDump {
		dump, err := a.dumpDatabase(ctx)
		if err != nil {
			return nil, &apiError{err: fmt.Errorf("db dump: %w", err)}
		}
		members = append(members, struct {
			name string
			data []byte
		}{bundleDBDumpName, dump})
	}
	for _, m := range members {
		hdr := &tar.Header{
			Name:     m.name,
			Mode:     0o644,
			Size:     int64(len(m.data)),
			ModTime:  manifest.ExportedAt,
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, &apiError{err: err}
		}
		if _, err := tw.Write(m.data); err != nil {
			return nil, &apiError{err: err}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, &apiError{err: err}
	}
	if err := gz.Close(); err != nil {
		return nil, &apiError{err: err}
	}
	return buf.Bytes(), nil
}

// buildBundleEntries converts DB file rows to bundle entries and collects
// channel ids, folder/file counts and total size.
func buildBundleEntries(files []jetmodel.Files) (entries []BundleFileEntry, channelIDs []int64, folderCount, fileCount int, totalSize int64) {
	entries = make([]BundleFileEntry, 0, len(files))
	chanSet := make(map[int64]struct{})
	for _, f := range files {
		entry := BundleFileEntry{
			ID:        f.ID.String(),
			Name:      f.Name,
			Type:      f.Type,
			MimeType:  f.MimeType,
			Category:  f.Category,
			Size:      f.Size,
			Encrypted: f.Encrypted,
			Hash:      f.Hash,
			ChannelID: f.ChannelID,
			CreatedAt: utils.Ptr(f.CreatedAt),
			UpdatedAt: utils.Ptr(f.UpdatedAt),
		}
		if f.ParentID != nil {
			entry.ParentID = utils.Ptr(f.ParentID.String())
		}
		if f.Parts != nil {
			for _, p := range f.Parts.Data {
				entry.Parts = append(entry.Parts, BundlePart{MessageID: p.ID, Salt: p.Salt})
			}
		}
		if f.ChannelID != nil {
			if _, ok := chanSet[*f.ChannelID]; !ok {
				chanSet[*f.ChannelID] = struct{}{}
				channelIDs = append(channelIDs, *f.ChannelID)
			}
		}
		if f.Type == "folder" {
			folderCount++
		} else {
			fileCount++
			if f.Size != nil {
				totalSize += *f.Size
			}
		}
		entries = append(entries, entry)
	}
	sort.Slice(channelIDs, func(i, j int) bool { return channelIDs[i] < channelIDs[j] })
	return entries, channelIDs, folderCount, fileCount, totalSize
}

// buildTree renders the folder hierarchy as "dir/" lines sorted parents first.
func buildTree(entries []BundleFileEntry) []string {
	byID := make(map[string]BundleFileEntry, len(entries))
	children := make(map[string][]string)
	for _, e := range entries {
		byID[e.ID] = e
		if e.ParentID != nil {
			children[*e.ParentID] = append(children[*e.ParentID], e.ID)
		}
	}
	// find roots (no parent, or parent not present)
	var roots []string
	for _, e := range entries {
		if e.ParentID == nil {
			roots = append(roots, e.ID)
			continue
		}
		if _, ok := byID[*e.ParentID]; !ok {
			roots = append(roots, e.ID)
		}
	}
	sort.SliceStable(roots, func(i, j int) bool {
		ti := byID[roots[i]].Type
		tj := byID[roots[j]].Type
		if ti != tj {
			return ti == "folder"
		}
		return byID[roots[i]].Name < byID[roots[j]].Name
	})

	var lines []string
	var walk func(id, prefix string)
	walk = func(id, prefix string) {
		e := byID[id]
		name := e.Name
		line := prefix + name
		if e.Type == "folder" {
			line += "/"
		}
		lines = append(lines, line)
		if e.Type != "folder" {
			return
		}
		kids := children[id]
		sorted := make([]string, len(kids))
		copy(sorted, kids)
		sort.SliceStable(sorted, func(i, j int) bool {
			ti := byID[sorted[i]].Type
			tj := byID[sorted[j]].Type
			if ti != tj {
				return ti == "folder"
			}
			return byID[sorted[i]].Name < byID[sorted[j]].Name
		})
		for _, kid := range sorted {
			walk(kid, prefix+name+"/")
		}
	}
	for _, r := range roots {
		walk(r, "")
	}
	if lines == nil {
		lines = []string{}
	}
	return lines
}

// parsedBundle holds the decoded members of an uploaded bundle.
type parsedBundle struct {
	Manifest *BundleManifest
	Metadata *BundleMetadata
	// DBDump is the optional postgres.dump SQL member (nil when absent).
	DBDump []byte
}

// parseBundle reads a .tar.gz stream and returns manifest and metadata.
func parseBundle(r io.Reader) (*BundleManifest, *BundleMetadata, error) {
	parsed, err := parseBundleFull(r)
	if err != nil {
		return nil, nil, err
	}
	return parsed.Manifest, parsed.Metadata, nil
}

// parseBundleFull reads a .tar.gz stream and returns manifest, metadata and
// the optional postgres.dump member.
func parseBundleFull(r io.Reader) (*parsedBundle, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("bundle is not a valid .tar.gz: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)

	var manifestBytes, metadataBytes, dumpBytes []byte
	const maxMemberSize = 256 << 20
	const maxDumpSize = 1 << 30 // 1 GiB cap for an optional SQL dump
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read bundle: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		name := strings.TrimPrefix(hdr.Name, "./")
		switch name {
		case bundleManifestName:
			b, err := readLimited(tr, maxMemberSize)
			if err != nil {
				return nil, err
			}
			manifestBytes = b
		case bundleMetadataName:
			b, err := readLimited(tr, maxMemberSize)
			if err != nil {
				return nil, err
			}
			metadataBytes = b
		case bundleDBDumpName:
			b, err := readLimited(tr, maxDumpSize)
			if err != nil {
				return nil, err
			}
			dumpBytes = b
		}
	}
	if len(manifestBytes) == 0 {
		return nil, errors.New("bundle is missing manifest.json")
	}
	if len(metadataBytes) == 0 {
		return nil, errors.New("bundle is missing metadata.json")
	}

	var manifest BundleManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return nil, fmt.Errorf("invalid manifest.json: %w", err)
	}
	var metadata BundleMetadata
	if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
		return nil, fmt.Errorf("invalid metadata.json: %w", err)
	}
	if len(dumpBytes) > 0 {
		metadata.HasDBDump = true
	}
	return &parsedBundle{Manifest: &manifest, Metadata: &metadata, DBDump: dumpBytes}, nil
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	limited := io.LimitReader(r, limit+1)
	b, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("bundle member too large")
	}
	return b, nil
}

// BackupPreviewFromReader validates the bundle and reports what a restore would do.
func (a *apiService) BackupPreviewFromReader(ctx context.Context, r io.Reader) (*BackupPreview, error) {
	userID := auth.User(ctx)
	if userID == 0 {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("not authenticated")}
	}
	parsed, err := parseBundleFull(r)
	if err != nil {
		return nil, &apiError{code: http.StatusBadRequest, err: err}
	}
	manifest, metadata := parsed.Manifest, parsed.Metadata

	preview := &BackupPreview{
		Manifest:     *manifest,
		TargetUserID: userID,
		ChannelIDs:   manifest.ChannelIDs,
		HasDBDump:    len(parsed.DBDump) > 0,
	}
	if len(parsed.DBDump) > 0 {
		preview.DBDumpSizeBytes = int64(len(parsed.DBDump))
		preview.Warnings = append(preview.Warnings,
			"Gói sao lưu có kèm dump cơ sở dữ liệu (postgres.dump). Khi khôi phục, dump sẽ được nạp lại vào cơ sở dữ liệu hiện tại (ghi đè dữ liệu hiện có) nếu chọn.")
	}
	if preview.ChannelIDs == nil {
		preview.ChannelIDs = []int64{}
	}

	if err := validateManifest(manifest); err != nil {
		preview.Compatible = false
		preview.Message = err.Error()
	} else {
		preview.Compatible = true
	}

	preview.FolderCount = metadata.FolderCount
	preview.FileCount = metadata.FileCount
	preview.TotalSize = metadata.TotalSize
	preview.SourceUserID = metadata.UserID
	preview.SourceUserName = metadata.UserName
	if preview.FolderCount == 0 && preview.FileCount == 0 {
		for _, e := range metadata.Files {
			if e.Type == "folder" {
				preview.FolderCount++
			} else {
				preview.FileCount++
				if e.Size != nil {
					preview.TotalSize += *e.Size
				}
			}
		}
	}

	// Telegram session availability
	jwtUser := auth.JWTUser(ctx)
	preview.HasTelegramSession = jwtUser != nil && jwtUser.TgSession != ""
	if !preview.HasTelegramSession {
		preview.Warnings = append(preview.Warnings,
			"Phiên Telegram không có sẵn: các tệp vẫn được khôi phục nhưng không thể tải/stream cho đến khi đăng nhập lại Telegram.")
	}

	// Check channel access via Telegram when a session exists.
	if preview.HasTelegramSession {
		access := a.checkChannelAccess(ctx, jwtUser.TgSession, manifest.ChannelIDs)
		preview.ChannelAccess = access
		for _, c := range access {
			if !c.Accessible {
				preview.Warnings = append(preview.Warnings,
					fmt.Sprintf("Không có quyền truy cập kênh %d (%s): %s", c.ChannelID, c.ChannelName, c.Error))
			}
		}
	} else if len(manifest.ChannelIDs) > 0 {
		for _, id := range manifest.ChannelIDs {
			preview.ChannelAccess = append(preview.ChannelAccess, ChannelAccess{
				ChannelID:  id,
				Accessible: false,
				Error:      "no telegram session",
			})
		}
	}
	if !preview.Compatible {
		return preview, nil
	}
	return preview, nil
}

func validateManifest(m *BundleManifest) error {
	if m == nil {
		return errors.New("missing manifest")
	}
	if m.SchemaVersion <= 0 {
		return errors.New("manifest schema_version is missing")
	}
	if m.SchemaVersion > BundleFormatVersion {
		return fmt.Errorf("bundle schema_version %d is newer than supported %d; upgrade Teldrive first", m.SchemaVersion, BundleFormatVersion)
	}
	return nil
}

// checkChannelAccess asks Telegram whether the current session can see each
// channel. The Telegram calls are bounded by a short timeout: a dead or
// revoked session must never hang the preview/restore request.
func (a *apiService) checkChannelAccess(ctx context.Context, tgSession string, ids []int64) []ChannelAccess {
	out := make([]ChannelAccess, 0, len(ids))
	if len(ids) == 0 {
		return out
	}
	checkCtx, cancel := context.WithTimeout(ctx, channelAccessTimeout)
	defer cancel()
	client, err := a.telegram.AuthClient(checkCtx, tgSession, 1)
	if err != nil {
		for _, id := range ids {
			out = append(out, ChannelAccess{ChannelID: id, Accessible: false, Error: "telegram client unavailable"})
		}
		return out
	}
	// gotd requires all API calls to happen inside client.Run(); calling
	// GetChannelFull directly on a fresh client blocks in waitSession until the
	// timeout ("telegram check timed out"). Run once for all ids.
	results := make(map[int64]ChannelAccess, len(ids))
	runErr := a.telegram.RunWithAuth(checkCtx, client, "", func(runCtx context.Context) error {
		for _, id := range ids {
			access := ChannelAccess{ChannelID: id}
			channel, gerr := a.telegram.GetChannelFull(runCtx, client, id)
			if gerr != nil {
				access.Accessible = false
				access.Error = gerr.Error()
			} else {
				access.Accessible = true
				access.ChannelName = channel.Title
			}
			results[id] = access
		}
		return nil
	})
	for _, id := range ids {
		access, ok := results[id]
		if !ok {
			access = ChannelAccess{ChannelID: id, Accessible: false}
			switch {
			case checkCtx.Err() == context.DeadlineExceeded:
				access.Error = "telegram check timed out"
			case runErr != nil:
				access.Error = runErr.Error()
			default:
				access.Error = "telegram client unavailable"
			}
		}
		out = append(out, access)
	}
	return out
}

const channelAccessTimeout = 15 * time.Second

// BackupRestore imports a bundle for the current admin user in a single DB
// transaction. Parent folders are inserted before their children.
func (a *apiService) BackupRestore(ctx context.Context, r io.Reader) (*BackupImportReport, error) {
	userID := auth.User(ctx)
	if userID == 0 {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("not authenticated")}
	}
	parsed, err := parseBundleFull(r)
	if err != nil {
		return nil, &apiError{code: http.StatusBadRequest, err: err}
	}
	manifest, metadata := parsed.Manifest, parsed.Metadata
	if err := validateManifest(manifest); err != nil {
		return nil, &apiError{code: http.StatusBadRequest, err: err}
	}

	// Build the ordered list: folders (parents before children), then files.
	ordered, err := orderEntries(metadata.Files)
	if err != nil {
		return nil, &apiError{code: http.StatusBadRequest, err: err}
	}

	report := &BackupImportReport{
		ChannelIDs:     manifest.ChannelIDs,
		SourceUserID:   metadata.UserID,
		RemappedUserID: userID,
	}
	if report.ChannelIDs == nil {
		report.ChannelIDs = []int64{}
	}

	// If the bundle carries a PostgreSQL dump and the caller requested DB
	// restore, replay it first so users/password_hash/scan_tasks/topic_id and
	// every other table/column snapshot are kept, then apply metadata on top.
	if len(parsed.DBDump) > 0 && a.shouldRestoreDBDump(ctx) {
		msg, dbErr := a.restoreDatabaseDump(ctx, parsed.DBDump)
		if dbErr != nil {
			return nil, &apiError{code: http.StatusInternalServerError, err: fmt.Errorf("restore db dump: %w", dbErr)}
		}
		report.DBRestored = true
		report.DBMessage = msg
	} else if len(parsed.DBDump) > 0 {
		report.Warnings = append(report.Warnings,
			"Gói có kèm postgres.dump nhưng không chọn khôi phục DB dump; chỉ dữ liệu metadata được áp dụng.")
	}

	// Check Telegram access up front (non-fatal) so the report can warn.
	jwtUser := auth.JWTUser(ctx)
	if jwtUser != nil && jwtUser.TgSession != "" {
		for _, c := range a.checkChannelAccess(ctx, jwtUser.TgSession, manifest.ChannelIDs) {
			if !c.Accessible {
				report.MissingChannels = append(report.MissingChannels, c.ChannelID)
				report.Warnings = append(report.Warnings,
					fmt.Sprintf("Không có quyền truy cập kênh %d (%s): %s", c.ChannelID, c.ChannelName, c.Error))
			}
		}
	} else if len(manifest.ChannelIDs) > 0 {
		report.MissingChannels = append(report.MissingChannels, manifest.ChannelIDs...)
		report.Warnings = append(report.Warnings,
			"Phiên Telegram không có sẵn: các tệp vẫn được khôi phục nhưng không thể tải/stream cho đến khi đăng nhập lại Telegram.")
	}

	// Track id remapping: old id -> new uuid for entries that need new ids
	// (either fresh random id or existing folder path match).
	idMap := make(map[string]uuid.UUID, len(ordered))

	err = a.repo.WithTx(ctx, func(txCtx context.Context) error {
		for _, entry := range ordered {
			newID, newParent, skip, err := a.prepareRestoreEntry(txCtx, userID, entry, idMap)
			if err != nil {
				return err
			}
			if skip {
				// existing folder (e.g. the drive root): still map old id -> its id
				// so children attach to it.
				idMap[entry.ID] = newID
				report.FolderCount++
				continue
			}
			idMap[entry.ID] = newID

			row := &jetmodel.Files{
				ID:        newID,
				Name:      entry.Name,
				Type:      entry.Type,
				MimeType:  entry.MimeType,
				UserID:    userID,
				Status:    utils.Ptr(constants.FileStatusActive.String()),
				ParentID:  newParent,
				Category:  entry.Category,
				Size:      entry.Size,
				Encrypted: entry.Encrypted,
				Hash:      entry.Hash,
				ChannelID: entry.ChannelID,
				CreatedAt: valueOrNow(entry.CreatedAt),
				UpdatedAt: valueOrNow(entry.UpdatedAt),
			}
			if entry.Type != "folder" {
				if len(entry.Parts) > 0 {
					row.Parts = bundlePartsToJSONB(entry.Parts)
				}
				report.FileCount++
				if entry.Size != nil {
					report.TotalSize += *entry.Size
				}
			} else {
				report.FolderCount++
			}
			if err := a.repo.Files.UpsertActive(txCtx, row); err != nil {
				// Restoring twice over the same data: an existing active row with
				// the same natural key is updated by UpsertActive, so this is rare.
				return fmt.Errorf("restore %q: %w", entry.Name, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, &apiError{code: http.StatusInternalServerError, err: err}
	}

	// Ensure the root folder exists for the target user (in case the bundle
	// did not contain one or the user is brand new).
	if err := a.ensureRootFolder(ctx, userID); err != nil {
		report.Warnings = append(report.Warnings, "Không tạo được thư mục gốc: "+err.Error())
	}

	a.invalidateAllUserFiles(ctx, userID)
	return report, nil
}

// orderEntries returns folders in topological order (parents first) followed by files.
func orderEntries(files []BundleFileEntry) ([]BundleFileEntry, error) {
	byID := make(map[string]BundleFileEntry, len(files))
	for _, f := range files {
		if f.ID == "" {
			return nil, errors.New("metadata entry has empty id")
		}
		byID[f.ID] = f
	}
	state := make(map[string]int, len(files)) // 0=unvisited 1=visiting 2=done
	var folders []BundleFileEntry
	var filesOnly []BundleFileEntry

	var visit func(id string) error
	visit = func(id string) error {
		switch state[id] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("metadata contains a folder cycle at %q", id)
		}
		entry, ok := byID[id]
		if !ok {
			return nil
		}
		state[id] = 1
		if entry.ParentID != nil {
			if _, ok := byID[*entry.ParentID]; ok {
				if err := visit(*entry.ParentID); err != nil {
					return err
				}
			}
		}
		state[id] = 2
		if entry.Type == "folder" {
			folders = append(folders, entry)
		} else {
			filesOnly = append(filesOnly, entry)
		}
		return nil
	}
	// Deterministic iteration
	ids := make([]string, 0, len(files))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := visit(id); err != nil {
			return nil, err
		}
	}
	// Files must also come after folders; folders list is already parent-first.
	out := make([]BundleFileEntry, 0, len(files))
	out = append(out, folders...)
	out = append(out, filesOnly...)
	return out, nil
}

// prepareRestoreEntry resolves the parent remap and decides whether the entry
// already exists (same parent + name + type) so restore is idempotent.
func (a *apiService) prepareRestoreEntry(ctx context.Context, userID int64, entry BundleFileEntry, idMap map[string]uuid.UUID) (uuid.UUID, *uuid.UUID, bool, error) {
	var newParent *uuid.UUID
	if entry.ParentID != nil {
		if p, ok := idMap[*entry.ParentID]; ok {
			parentCopy := p
			newParent = &parentCopy
		} else {
			// Parent missing from bundle: attach to root (nil parent means root-level).
			newParent = nil
		}
	}
	// Reuse an existing entry with the same natural key (parent + name) so that
	// re-importing a bundle updates in place instead of creating duplicates.
	// This also covers the drive root folder ("root" with no parent).
	if existing, err := a.repo.Files.GetActiveByNameAndParent(ctx, userID, entry.Name, newParent); err == nil {
		if existing.Type == entry.Type {
			// Skip root folder recreation, but reuse every other existing id.
			return existing.ID, newParent, existing.Name == "root" && existing.Type == "folder" && newParent == nil, nil
		}
	}
	// New entry: fresh UUID under the current admin (user_id is remapped).
	return uuid.New(), newParent, false, nil
}

func valueOrNow(t *time.Time) time.Time {
	if t != nil && !t.IsZero() {
		return *t
	}
	return time.Now().UTC()
}

func (a *apiService) invalidateAllUserFiles(ctx context.Context, userID int64) {
	// cache entries are keyed per file id; restore creates new ids so there is
	// nothing stale to evict beyond the user-level peer cache.
	_ = ctx
	_ = userID
}

// bundlePartsToJSONB converts bundle parts (message ids + salts) into the
// database JSONB parts representation.
func bundlePartsToJSONB(parts []BundlePart) *dbtypes.JSONB[dbtypes.Parts] {
	converted := make(dbtypes.Parts, 0, len(parts))
	for _, p := range parts {
		converted = append(converted, dbtypes.Part{ID: p.MessageID, Salt: p.Salt})
	}
	jb := dbtypes.NewJSONB(converted)
	return &jb
}

// dumpDatabase runs pg_dump against the configured data source and returns
// the plain SQL dump. It is used only when the caller explicitly requested
// include_db_dump; the regular metadata bundle never runs an external binary.
func (a *apiService) dumpDatabase(ctx context.Context) ([]byte, error) {
	if a.cnf == nil || a.cnf.DB.DataSource == "" {
		return nil, errors.New("database data source is not configured")
	}
	pgDump, err := exec.LookPath("pg_dump")
	if err != nil {
		return nil, errors.New("pg_dump binary not available in server image")
	}
	dumpCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	// --clean --if-exists makes the dump re-runnable on an existing database
	// (DROP ... IF EXISTS before CREATE), which is what the in-app restore
	// needs when the target DB is not empty.
	cmd := exec.CommandContext(dumpCtx, pgDump, "--no-owner", "--no-privileges", "--inserts", "--clean", "--if-exists", "--dbname", a.cnf.DB.DataSource)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	if out.Len() == 0 {
		return nil, errors.New("pg_dump produced empty output")
	}
	return out.Bytes(), nil
}

type restoreDBDumpKey struct{}

// shouldRestoreDBDump reports whether the caller opted in to replaying a
// postgres.dump member during the import (via X-Restore-DB: 1/true).
func (a *apiService) shouldRestoreDBDump(ctx context.Context) bool {
	v, _ := ctx.Value(restoreDBDumpKey{}).(bool)
	return v
}

// restoreDatabaseDump replays a plain SQL pg_dump (from the bundle's
// postgres.dump member) into the configured database using psql. The dump is
// applied with ON_ERROR_STOP=1; the teldrive schema is preserved, including
// password_hash, scan_tasks and topic_id columns. A psql binary must exist
// in the server image (postgresql-client in the alpine runtime image).
func (a *apiService) restoreDatabaseDump(ctx context.Context, dump []byte) (string, error) {
	if a.cnf == nil || a.cnf.DB.DataSource == "" {
		return "", errors.New("database data source is not configured")
	}
	psql, err := exec.LookPath("psql")
	if err != nil {
		return "", errors.New("psql binary not available in server image")
	}
	dumpCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	// psql has no --no-owner/--no-privileges flags (those belong to pg_dump /
	// pg_restore); use ON_ERROR_STOP so a failed statement aborts the restore.
	cmd := exec.CommandContext(dumpCtx, psql, "--set", "ON_ERROR_STOP=1", "--dbname", a.cnf.DB.DataSource, "--quiet")
	cmd.Stdin = bytes.NewReader(dump)
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	cmd.Stdout = io.Discard
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return fmt.Sprintf("Đã nạp postgres.dump (%d bytes) vào cơ sở dữ liệu", len(dump)), nil
}
