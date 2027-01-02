package services

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/message/styling"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"github.com/tgdrive/teldrive/internal/api"
	"github.com/tgdrive/teldrive/internal/auth"
	"github.com/tgdrive/teldrive/internal/tgc"
	"github.com/tgdrive/teldrive/internal/version"
	"go.uber.org/zap"

	"github.com/tgdrive/teldrive/internal/logging"
)

const (
	// backupChannelPrefix names backup bundles uploaded to Telegram so they can
	// be found again without relying on a database flag.
	backupChannelPrefix = "teldrive-backup_"
	// backupChannelScanLimit is how many recent channel messages are inspected
	// when looking for the newest backup bundle.
	backupChannelScanLimit = 100
	// backupChannelMaxSize caps the bundle size that can be uploaded/downloaded
	// through a Telegram channel (2 GiB theoretical bot limit; user MTProto is
	// larger, but keep a sane guard).
	backupChannelMaxSize = 4 << 30
)

var (
	backupFileNamePattern = regexp.MustCompile(`^teldrive-backup_\d{8}-\d{6}_(meta|pgdump)\.tar\.gz$`)
	sha256Pattern         = regexp.MustCompile(`(?i)sha256[:=]\s*([0-9a-f]{64})`)
)

// backupBundleCache keeps a downloaded backup bundle in memory for a short
// while, keyed by channel+message, so preview and the confirmed restore do
// not download the file from Telegram twice.
type backupBundleCache struct {
	mu      sync.Mutex
	entries map[string]*backupBundleEntry
}

type backupBundleEntry struct {
	data      []byte
	sha256    string
	expiresAt time.Time
}

func newBackupBundleCache() *backupBundleCache {
	return &backupBundleCache{entries: make(map[string]*backupBundleEntry)}
}

func (c *backupBundleCache) key(channelID int64, messageID int) string {
	return fmt.Sprintf("%d:%d", channelID, messageID)
}

func (c *backupBundleCache) put(channelID int64, messageID int, data []byte, sha string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	// drop expired entries and keep the cache bounded (max 3 bundles)
	for k, e := range c.entries {
		if now.After(e.expiresAt) {
			delete(c.entries, k)
		}
	}
	if len(c.entries) >= 3 {
		var oldestKey string
		var oldest time.Time
		for k, e := range c.entries {
			if oldestKey == "" || e.expiresAt.Before(oldest) {
				oldestKey, oldest = k, e.expiresAt
			}
		}
		delete(c.entries, oldestKey)
	}
	c.entries[c.key(channelID, messageID)] = &backupBundleEntry{data: data, sha256: sha, expiresAt: now.Add(15 * time.Minute)}
}

func (c *backupBundleCache) get(channelID int64, messageID int) ([]byte, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[c.key(channelID, messageID)]
	if !ok || time.Now().After(e.expiresAt) {
		if ok {
			delete(c.entries, c.key(channelID, messageID))
		}
		return nil, "", false
	}
	return e.data, e.sha256, true
}

func backupKindLabel(includeDBDump bool) string {
	if includeDBDump {
		return "pgdump"
	}
	return "meta"
}

// buildBackupFileName returns a normalized filename that identifies the
// backup timestamp and whether it contains postgres.dump.
func buildBackupFileName(t time.Time, includeDBDump bool) string {
	return fmt.Sprintf("%s%s_%s.tar.gz", backupChannelPrefix, t.UTC().Format("20060102-150405"), backupKindLabel(includeDBDump))
}

func backupBundleSHA256(bundle []byte) string {
	sum := sha256.Sum256(bundle)
	return hex.EncodeToString(sum[:])
}

// buildBackupCaption builds a Telegram caption with all identifying details.
func buildBackupCaption(includeDBDump bool, exportedAt time.Time, size int64, sha, extra string) string {
	lines := []string{
		"Teldrive backup",
		fmt.Sprintf("version: %s", version.Version),
		fmt.Sprintf("created: %s", exportedAt.UTC().Format(time.RFC3339)),
		fmt.Sprintf("has_postgres_dump: %t", includeDBDump),
		fmt.Sprintf("size_bytes: %d", size),
		fmt.Sprintf("size: %s", humanBytes(size)),
		fmt.Sprintf("sha256: %s", sha),
	}
	if strings.TrimSpace(extra) != "" {
		lines = append(lines, strings.TrimSpace(extra))
	}
	return strings.Join(lines, "\n")
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	value := float64(n)
	i := -1
	for value >= unit && i < len(units)-1 {
		value /= unit
		i++
	}
	return fmt.Sprintf("%.1f %s", value, units[i])
}

// backupChannelClient creates a Telegram user (MTProto) client from the
// signed-in user's session. Using the user session (not a bot/token) allows
// large uploads without the 50 MB Bot API limit and keeps the bundle on the
// user's own Telegram account.
func (a *apiService) backupChannelClient(ctx context.Context) (TelegramClient, error) {
	jwtUser := auth.JWTUser(ctx)
	if jwtUser == nil || jwtUser.TgSession == "" {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("Telegram session is not available; re-login with Telegram OTP first")}
	}
	client, err := a.telegram.AuthClient(ctx, jwtUser.TgSession, 3)
	if err != nil {
		return nil, &apiError{code: http.StatusBadGateway, err: fmt.Errorf("telegram client: %w", err)}
	}
	return client, nil
}

// resolveBackupChannel checks the channel exists and returns its input
// channel and title.
func (a *apiService) resolveBackupChannel(ctx context.Context, client TelegramClient, channelID int64) (*tg.InputChannel, string, error) {
	if channelID == 0 {
		return nil, "", &apiError{code: http.StatusBadRequest, err: errors.New("channelId is required")}
	}
	channel, err := a.telegram.GetChannelFull(ctx, client, channelID)
	if err != nil {
		return nil, "", &apiError{code: http.StatusBadRequest, err: fmt.Errorf("channel %d is not accessible: %w", channelID, err)}
	}
	return &tg.InputChannel{ChannelID: channel.ID, AccessHash: channel.AccessHash}, channel.Title, nil
}

// BackupChannelSendToChannel builds a backup bundle and uploads it to a
// Telegram channel using the signed-in user's MTProto session.
func (a *apiService) BackupSendToChannel(ctx context.Context, req *api.BackupChannelSendRequest) (*api.BackupChannelSendResult, error) {
	userID := auth.User(ctx)
	if userID == 0 {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("not authenticated")}
	}
	if req == nil || req.ChannelId == 0 {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("channelId is required")}
	}

	includeSecrets := req.IncludeSecrets.Or(false)
	includeDBDump := req.IncludeDbDump.Or(false)
	// The bundle is generated once; include_secrets is mutually exclusive with
	// sending to Telegram to avoid leaking the JWT secret/encryption key there.
	if includeSecrets {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("include_secrets cannot be used when sending to a Telegram channel")}
	}

	logger := logging.Component("BACKUP").With(zap.Int64("user_id", userID), zap.Int64("channel_id", req.ChannelId), zap.Bool("include_db_dump", includeDBDump))
	logger.Info("backup.channel_send_started")

	bundle, err := a.BackupExportWithOptions(ctx, false, includeDBDump)
	if err != nil {
		return nil, err
	}
	if int64(len(bundle)) > backupChannelMaxSize {
		return nil, &apiError{code: http.StatusRequestEntityTooLarge, err: fmt.Errorf("backup bundle too large: %d bytes", len(bundle))}
	}

	client, err := a.backupChannelClient(ctx)
	if err != nil {
		return nil, err
	}
	inputChannel, channelName, err := a.resolveBackupChannel(ctx, client, req.ChannelId)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	fileName := buildBackupFileName(now, includeDBDump)
	sha := backupBundleSHA256(bundle)
	caption := buildBackupCaption(includeDBDump, now, int64(len(bundle)), sha, req.Caption.Or(""))

	// Detach from the HTTP request context: the upload happens server-side
	// and must not be aborted if the browser/proxy (Cloudflare Tunnel) drops
	// the connection while a large bundle is still being uploaded.
	var messageID int
	uploadBase := context.WithoutCancel(ctx)
	err = a.telegram.RunWithAuth(uploadBase, client, "", func(runCtx context.Context) error {
		uploadCtx, cancel := context.WithTimeout(runCtx, 30*time.Minute)
		defer cancel()

		u := uploader.NewUploader(client.API()).WithThreads(4).WithPartSize(512 * 1024)
		upload, err := u.Upload(uploadCtx, uploader.NewUpload(fileName, bytes.NewReader(bundle), int64(len(bundle))))
		if err != nil {
			return fmt.Errorf("upload backup bundle: %w", err)
		}

		document := message.UploadedDocument(upload, styling.Plain(caption)).
			Filename(fileName).
			MIME("application/gzip").
			ForceFile(true)
		sender := message.NewSender(client.API())
		target := sender.To(&tg.InputPeerChannel{ChannelID: inputChannel.ChannelID, AccessHash: inputChannel.AccessHash})

		res, err := target.Media(uploadCtx, document)
		if err != nil {
			return fmt.Errorf("send backup bundle to channel: %w", err)
		}
		updates, ok := res.(*tg.Updates)
		if !ok {
			return fmt.Errorf("unexpected send response %T", res)
		}
		for _, update := range updates.Updates {
			channelMsg, ok := update.(*tg.UpdateNewChannelMessage)
			if !ok {
				continue
			}
			msg, ok := channelMsg.Message.AsNotEmpty()
			if !ok {
				continue
			}
			if tgMessage, ok := msg.(*tg.Message); ok {
				messageID = tgMessage.ID
				break
			}
		}
		if messageID == 0 {
			return errors.New("backup message not found in send response")
		}
		return nil
	})
	if err != nil {
		logger.Error("backup.channel_send_failed", zap.Error(err))
		return nil, &apiError{code: http.StatusBadGateway, err: err}
	}

	// Remember the last backup channel for a user in the in-memory cache so the
	// UI can default to it next time (best-effort).
	_ = a.cache.Set(ctx, backupChannelCacheKey(userID), req.ChannelId, 0)

	logger.Info("backup.channel_send_done",
		zap.String("file_name", fileName),
		zap.Int("message_id", messageID),
		zap.String("sha256", sha),
		zap.Int64("size", int64(len(bundle))))

	result := &api.BackupChannelSendResult{
		ChannelID: req.ChannelId,
		MessageID: messageID,
		FileName:  fileName,
		Size:      int64(len(bundle)),
		SHA256:    sha,
		Caption:   caption,
	}
	if channelName != "" {
		result.ChannelName.SetTo(channelName)
	}
	if includeDBDump {
		result.HasDbDump.SetTo(true)
	}
	return result, nil
}

func backupChannelCacheKey(userID int64) string {
	return fmt.Sprintf("backup:lastchannel:%d", userID)
}

// backupChannelDocInfo describes one teldrive backup document found in a channel.
type backupChannelDocInfo struct {
	MessageID int
	Document  *tg.Document
	FileName  string
	Caption   string
	Date      time.Time
}

// isBackupFileName reports whether a Telegram document name matches the
// teldrive backup naming convention.
func isBackupFileName(name string) bool {
	base := name
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	return strings.HasPrefix(base, backupChannelPrefix) && strings.HasSuffix(base, ".tar.gz")
}

func documentFileName(doc *tg.Document) string {
	for _, attr := range doc.Attributes {
		if fn, ok := attr.(*tg.DocumentAttributeFilename); ok && fn.FileName != "" {
			return fn.FileName
		}
	}
	return ""
}

// findBackupMessages scans recent channel history and returns backup bundles,
// newest first (by message id, which grows over time in a channel).
func (a *apiService) findBackupMessages(ctx context.Context, client TelegramClient, input *tg.InputChannel, limit int) ([]backupChannelDocInfo, error) {
	if limit <= 0 || limit > 500 {
		limit = backupChannelScanLimit
	}
	peer := &tg.InputPeerChannel{ChannelID: input.ChannelID, AccessHash: input.AccessHash}
	var out []backupChannelDocInfo
	var err error
	runErr := a.telegram.RunWithAuth(context.WithoutCancel(ctx), client, "", func(runCtx context.Context) error {
		scanCtx, cancel := context.WithTimeout(runCtx, 30*time.Second)
		defer cancel()
		res, reqErr := client.API().MessagesGetHistory(scanCtx, &tg.MessagesGetHistoryRequest{
			Peer:  peer,
			Limit: limit,
			// Search all messages up to the newest one; offset_id=0 starts from the top.
		})
		if reqErr != nil {
			return fmt.Errorf("scan channel history: %w", reqErr)
		}
		var messages []tg.MessageClass
		switch r := res.(type) {
		case *tg.MessagesMessages:
			messages = r.Messages
		case *tg.MessagesMessagesSlice:
			messages = r.Messages
		case *tg.MessagesChannelMessages:
			messages = r.Messages
		}
		for _, item := range messages {
			msg, ok := item.(*tg.Message)
			if !ok {
				continue
			}
			media, ok := msg.Media.(*tg.MessageMediaDocument)
			if !ok {
				continue
			}
			doc, ok := media.Document.(*tg.Document)
			if !ok {
				continue
			}
			name := documentFileName(doc)
			if !isBackupFileName(name) {
				continue
			}
			out = append(out, backupChannelDocInfo{
				MessageID: msg.ID,
				Document:  doc,
				FileName:  name,
				Caption:   msg.Message,
				Date:      time.Unix(int64(msg.Date), 0).UTC(),
			})
		}
		return nil
	})
	if runErr != nil {
		err = runErr
	}
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MessageID > out[j].MessageID })
	return out, nil
}

// extractCaptionSHA256 pulls the sha256 value from a backup caption.
func extractCaptionSHA256(caption string) string {
	if m := sha256Pattern.FindStringSubmatch(caption); len(m) == 2 {
		return strings.ToLower(m[1])
	}
	return ""
}

// BackupFindLatestOnChannel scans a channel and returns the newest valid
// backup bundle with its metadata (name, date, size, has postgres.dump, sha256).
func (a *apiService) BackupFindLatestOnChannel(ctx context.Context, params api.BackupFindLatestOnChannelParams) (*api.BackupChannelLatest, error) {
	userID := auth.User(ctx)
	if userID == 0 {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("not authenticated")}
	}
	if params.ChannelId == 0 {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("channelId is required")}
	}
	client, err := a.backupChannelClient(ctx)
	if err != nil {
		return nil, err
	}
	inputChannel, channelName, err := a.resolveBackupChannel(ctx, client, params.ChannelId)
	if err != nil {
		return nil, err
	}
	limit := backupChannelScanLimit
	if v, ok := params.Limit.Get(); ok && v > 0 {
		limit = v
	}
	docs, err := a.findBackupMessages(ctx, client, inputChannel, limit)
	if err != nil {
		return nil, &apiError{code: http.StatusBadGateway, err: err}
	}
	// Remember the channel as last used for this user (best-effort).
	_ = a.cache.Set(ctx, backupChannelCacheKey(userID), params.ChannelId, 0)

	notFound := func(msg string) *api.BackupChannelLatest {
		out := &api.BackupChannelLatest{
			Found:     false,
			ChannelID: api.NewOptInt64(params.ChannelId),
		}
		if msg != "" {
			out.Message.SetTo(msg)
		}
		if channelName != "" {
			out.ChannelName.SetTo(channelName)
		}
		return out
	}

	logger := logging.Component("BACKUP").With(zap.Int64("user_id", userID), zap.Int64("channel_id", params.ChannelId))
	var lastErr string
	// Newest first: try each candidate until one is a valid bundle
	// (sha256 matches its caption when present, manifest.json parses).
	for i := range docs {
		d := &docs[i]
		if !backupFileNamePattern.MatchString(d.FileName) {
			continue
		}
		if d.Document.Size > backupChannelMaxSize {
			lastErr = fmt.Sprintf("%s: file too large (%d bytes)", d.FileName, d.Document.Size)
			continue
		}
		bundle, sha, ok := a.backupBundles.get(params.ChannelId, d.MessageID)
		if !ok {
			bundle, err = a.downloadBackupDocument(ctx, client, d.Document, logger)
			if err != nil {
				lastErr = fmt.Sprintf("%s: download failed: %v", d.FileName, err)
				continue
			}
			sha = backupBundleSHA256(bundle)
			if expected := extractCaptionSHA256(d.Caption); expected != "" && expected != sha {
				lastErr = fmt.Sprintf("%s: sha256 mismatch (caption %s, actual %s)", d.FileName, expected, sha)
				continue
			}
			preview, perr := a.BackupPreviewFromReader(ctx, bytes.NewReader(bundle))
			if perr != nil || !preview.Compatible {
				lastErr = fmt.Sprintf("%s: invalid bundle: %v", d.FileName, perr)
				continue
			}
			a.backupBundles.put(params.ChannelId, d.MessageID, bundle, sha)
		}

		out := &api.BackupChannelLatest{
			Found:     true,
			ChannelID: api.NewOptInt64(params.ChannelId),
			MessageID: api.NewOptInt(d.MessageID),
			FileName:  api.NewOptString(d.FileName),
			FileSize:  api.NewOptInt64(d.Document.Size),
			CreatedAt: api.NewOptDateTime(d.Date),
			SHA256:    api.NewOptString(sha),
		}
		if channelName != "" {
			out.ChannelName.SetTo(channelName)
		}
		out.HasDbDump.SetTo(strings.Contains(d.FileName, "_pgdump"))
		if d.Caption != "" {
			out.Caption.SetTo(d.Caption)
		}
		return out, nil
	}
	if len(docs) == 0 {
		return notFound(channelNotBackupMessage), nil
	}
	msg := channelNotBackupMessage
	if lastErr != "" {
		msg = "Không tìm thấy bản sao lưu hợp lệ: " + lastErr
	}
	return notFound(msg), nil
}

var channelNotBackupMessage = "Không tìm thấy bản sao lưu teldrive-backup_* trong lịch sử kênh."

// downloadBackupDocument downloads a backup document from Telegram into memory.
func (a *apiService) downloadBackupDocument(ctx context.Context, client TelegramClient, doc *tg.Document, logger *zap.Logger) ([]byte, error) {
	if doc == nil {
		return nil, errors.New("missing document")
	}
	if doc.Size > backupChannelMaxSize {
		return nil, fmt.Errorf("backup file too large: %d bytes", doc.Size)
	}
	var data []byte
	err := a.telegram.RunWithAuth(context.WithoutCancel(ctx), client, "", func(runCtx context.Context) error {
		dlCtx, cancel := context.WithTimeout(runCtx, 30*time.Minute)
		defer cancel()
		location := doc.AsInputDocumentFileLocation()
		buf := &bytes.Buffer{}
		offset := int64(0)
		limit := int64(1024 * 1024)
		for {
			r, err := tgc.GetChunk(dlCtx, client.API(), location, offset, limit)
			if err != nil {
				return fmt.Errorf("download backup chunk at %d: %w", offset, err)
			}
			if len(r) == 0 {
				break
			}
			buf.Write(r)
			offset += int64(len(r))
			if offset >= doc.Size {
				break
			}
		}
		data = buf.Bytes()
		return nil
	})
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != doc.Size {
		logger.Warn("backup.download_size_mismatch", zap.Int("got", len(data)), zap.Int64("expected", doc.Size))
	}
	return data, nil
}

// BackupRestoreFromChannel downloads a backup bundle from a Telegram channel
// (latest by default or a specific message id), verifies sha256 when present
// and restores it using the same logic as manual import.
func (a *apiService) BackupRestoreFromChannel(ctx context.Context, req *api.BackupChannelRestoreRequest) (*api.BackupChannelRestoreResult, error) {
	userID := auth.User(ctx)
	if userID == 0 {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("not authenticated")}
	}
	if req == nil || req.ChannelId == 0 {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("channelId is required")}
	}
	logger := logging.Component("BACKUP").With(zap.Int64("user_id", userID), zap.Int64("channel_id", req.ChannelId))
	client, err := a.backupChannelClient(ctx)
	if err != nil {
		return nil, err
	}
	inputChannel, channelName, err := a.resolveBackupChannel(ctx, client, req.ChannelId)
	if err != nil {
		return nil, err
	}
	docs, err := a.findBackupMessages(ctx, client, inputChannel, backupChannelScanLimit)
	if err != nil {
		return nil, &apiError{code: http.StatusBadGateway, err: err}
	}
	var chosen *backupChannelDocInfo
	if msgID, ok := req.MessageId.Get(); ok && msgID > 0 {
		for i := range docs {
			if docs[i].MessageID == msgID {
				chosen = &docs[i]
				break
			}
		}
		if chosen == nil {
			return nil, &apiError{code: http.StatusNotFound, err: fmt.Errorf("backup message %d not found in channel", msgID)}
		}
	} else {
		for i := range docs {
			if backupFileNamePattern.MatchString(docs[i].FileName) {
				chosen = &docs[i]
				break
			}
		}
		if chosen == nil {
			return nil, &apiError{code: http.StatusNotFound, err: errors.New("no teldrive backup bundle found in channel history")}
		}
	}

	if int64(chosen.Document.Size) > backupChannelMaxSize {
		return nil, &apiError{code: http.StatusRequestEntityTooLarge, err: fmt.Errorf("backup file too large: %d bytes", chosen.Document.Size)}
	}

	bundle, sha, cached := a.backupBundles.get(req.ChannelId, chosen.MessageID)
	if !cached {
		bundle, err = a.downloadBackupDocument(ctx, client, chosen.Document, logger)
		if err != nil {
			return nil, &apiError{code: http.StatusBadGateway, err: err}
		}
		sha = backupBundleSHA256(bundle)
	}
	expected := extractCaptionSHA256(chosen.Caption)
	if expected != "" && expected != sha {
		return nil, &apiError{code: http.StatusBadRequest, err: fmt.Errorf("checksum mismatch: expected %s, got %s", expected, sha)}
	}

	preview, err := a.BackupPreviewFromReader(ctx, bytes.NewReader(bundle))
	if err != nil {
		return nil, err
	}
	if !preview.Compatible {
		return nil, &apiError{code: http.StatusBadRequest, err: fmt.Errorf("backup not compatible: %s", preview.Message)}
	}

	restoreDB := req.RestoreDbDump.Or(false)
	if restoreDB && !preview.HasDBDump {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("backup does not contain postgres.dump")}
	}
	restoreCtx := context.WithValue(ctx, restoreDBDumpKey{}, restoreDB)
	report, err := a.BackupRestore(restoreCtx, bytes.NewReader(bundle))
	if err != nil {
		return nil, err
	}

	apiPreview := toAPIBackupPreview(preview)
	result := &api.BackupChannelRestoreResult{
		Preview:   *apiPreview,
		Report:    *toAPIBackupReport(report),
		MessageID: api.NewOptInt(chosen.MessageID),
		FileName:  api.NewOptString(chosen.FileName),
		SHA256:    api.NewOptString(sha),
	}
	_ = channelName
	return result, nil
}
