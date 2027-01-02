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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/message/styling"
	"github.com/gotd/td/telegram/uploader"
	"github.com/gotd/td/tg"
	"github.com/tgdrive/teldrive/internal/api"
	"github.com/tgdrive/teldrive/internal/auth"
	"github.com/tgdrive/teldrive/internal/logging"
	"github.com/tgdrive/teldrive/internal/tgc"
	"github.com/tgdrive/teldrive/internal/version"
	"github.com/tgdrive/teldrive/pkg/types"
	"go.uber.org/zap"
)

const (
	// backupChannelPrefix names backup bundles uploaded to Telegram so they can
	// be found again without relying on a database flag.
	backupChannelPrefix = "teldrive-backup_"
	// backupChannelScanLimit is how many recent channel messages are inspected
	// when looking for the newest backup bundle.
	backupChannelScanLimit = 100
	// backupChannelMaxSize caps the bundle size that can be uploaded/downloaded
	// through a Telegram channel.
	backupChannelMaxSize = 4 << 30
	// backupJobTTL is how long a finished/failed job result stays pollable.
	backupJobTTL = time.Hour
	// backupJobMax keeps the in-memory job registry bounded.
	backupJobMax = 100
)

var (
	backupFileNamePattern = regexp.MustCompile(`^teldrive-backup_\d{8}-\d{6}_(meta|pgdump)\.tar\.gz$`)
	sha256Pattern         = regexp.MustCompile(`(?i)sha256[:=]\s*([0-9a-f]{64})`)
)

// ---------------------------------------------------------------------------
// Async job registry
// ---------------------------------------------------------------------------

// backupJob is the state of an async backup-to-channel send or channel restore.
type backupJob struct {
	mu        sync.RWMutex
	id        string
	userID    int64
	kind      api.BackupChannelJobKind
	status    api.BackupChannelJobStatus
	stage     string
	progress  int
	message   string
	errorCode int
	channelID int64
	send      *api.BackupChannelSendResult
	restore   *api.BackupChannelRestoreResult
	createdAt time.Time
	updatedAt time.Time
}

func (j *backupJob) setStage(stage string, progress int, msg string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stage = stage
	j.progress = progress
	if msg != "" {
		j.message = msg
	}
	j.updatedAt = time.Now()
}

func (j *backupJob) finish(send *api.BackupChannelSendResult, restore *api.BackupChannelRestoreResult) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.status = api.BackupChannelJobStatusDone
	j.stage = "done"
	j.progress = 100
	j.send = send
	j.restore = restore
	j.updatedAt = time.Now()
}

func (j *backupJob) fail(code int, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.status = api.BackupChannelJobStatusFailed
	j.stage = "failed"
	j.errorCode = code
	if err != nil {
		j.message = err.Error()
	}
	j.updatedAt = time.Now()
}

func (j *backupJob) snapshot() *api.BackupChannelJob {
	j.mu.RLock()
	defer j.mu.RUnlock()
	out := &api.BackupChannelJob{
		JobID:  j.id,
		Kind:   j.kind,
		Status: j.status,
		Stage:  j.stage,
		Progress: api.OptInt{
			Value: j.progress,
			Set:   true,
		},
	}
	if j.message != "" {
		out.Message.SetTo(j.message)
	}
	if j.errorCode != 0 {
		out.ErrorCode.SetTo(j.errorCode)
	}
	if j.channelID != 0 {
		out.ChannelID.SetTo(j.channelID)
	}
	if j.send != nil {
		out.Send.SetTo(*j.send)
	}
	if j.restore != nil {
		out.Restore.SetTo(*j.restore)
	}
	out.CreatedAt.SetTo(j.createdAt)
	return out
}

type backupJobRegistry struct {
	mu   sync.Mutex
	jobs map[string]*backupJob
}

func newBackupJobRegistry() *backupJobRegistry {
	return &backupJobRegistry{jobs: make(map[string]*backupJob)}
}

func (r *backupJobRegistry) add(job *backupJob) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for id, existing := range r.jobs {
		if now.Sub(existing.updatedAt) > backupJobTTL {
			delete(r.jobs, id)
		}
	}
	if len(r.jobs) >= backupJobMax {
		var oldestID string
		var oldestTime time.Time
		for id, existing := range r.jobs {
			if oldestID == "" || existing.updatedAt.Before(oldestTime) {
				oldestID, oldestTime = id, existing.updatedAt
			}
		}
		delete(r.jobs, oldestID)
	}
	r.jobs[job.id] = job
}

func (r *backupJobRegistry) get(id string) (*backupJob, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	job, ok := r.jobs[id]
	return job, ok
}

func newBackupJob(userID int64, kind api.BackupChannelJobKind, channelID int64) *backupJob {
	now := time.Now()
	return &backupJob{
		id:        uuid.NewString(),
		userID:    userID,
		kind:      kind,
		status:    api.BackupChannelJobStatusRunning,
		stage:     "queued",
		channelID: channelID,
		createdAt: now,
		updatedAt: now,
	}
}

// ---------------------------------------------------------------------------
// Channel ID normalization
// ---------------------------------------------------------------------------

// normalizeBackupChannelID accepts the channel id as stored in Teldrive
// (e.g. 3993163254) as well as the "supergroup" id used by Telegram clients
// with the -100 prefix (e.g. -1003993163254) and returns the internal id.
func normalizeBackupChannelID(id int64) (int64, error) {
	if id == 0 {
		return 0, errors.New("channelId is required")
	}
	if id < 0 {
		id = -id
	}
	// -100NNNNNNNNNN -> NNNNNNNNNN (remove the 100 prefix / 1e12 offset)
	if id >= 1_000_000_000_000 {
		id -= 1_000_000_000_000
	}
	if id <= 0 {
		return 0, fmt.Errorf("invalid channelId")
	}
	return id, nil
}

// parseBackupChannelID accepts a string form from APIs/UI and normalizes it.
func parseBackupChannelID(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, errors.New("channelId is required")
	}
	raw = strings.TrimPrefix(raw, "-100")
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid channelId %q", raw)
	}
	return normalizeBackupChannelID(n)
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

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

func extractCaptionSHA256(caption string) string {
	if m := sha256Pattern.FindStringSubmatch(caption); len(m) == 2 {
		return strings.ToLower(m[1])
	}
	return ""
}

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

func backupChannelCacheKey(userID int64) string {
	return fmt.Sprintf("backup:lastchannel:%d", userID)
}

// ---------------------------------------------------------------------------
// Telegram helpers
// ---------------------------------------------------------------------------

// backupChannelClient creates a Telegram user (MTProto) client from the
// stored Telegram session string. Using the user session (not a bot token)
// allows large uploads without the 50 MB Bot API limit.
func (a *apiService) backupChannelClient(tgSession string) (TelegramClient, error) {
	if strings.TrimSpace(tgSession) == "" {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("Telegram session is not available; re-login with Telegram OTP first")}
	}
	client, err := a.telegram.AuthClient(context.Background(), tgSession, 3)
	if err != nil {
		return nil, &apiError{code: http.StatusBadGateway, err: fmt.Errorf("telegram client: %w", err)}
	}
	return client, nil
}

// resolveBackupChannel checks the channel exists and returns its input
// channel and title. The Telegram call must run inside client.Run()
// (RunWithAuth), otherwise gotd blocks waiting for the session and fails with
// "waitSession: context canceled" when the request is aborted.
func (a *apiService) resolveBackupChannel(ctx context.Context, client TelegramClient, channelID int64) (input *tg.InputChannel, title string, err error) {
	norm, nerr := normalizeBackupChannelID(channelID)
	if nerr != nil {
		return nil, "", &apiError{code: http.StatusBadRequest, err: nerr}
	}
	runErr := a.telegram.RunWithAuth(ctx, client, "", func(runCtx context.Context) error {
		callCtx, cancel := context.WithTimeout(runCtx, 30*time.Second)
		defer cancel()
		channel, gerr := a.telegram.GetChannelFull(callCtx, client, norm)
		if gerr != nil {
			if callCtx.Err() == context.DeadlineExceeded {
				return &apiError{code: http.StatusGatewayTimeout, err: fmt.Errorf("telegram channel lookup timed out for %d", norm)}
			}
			return &apiError{code: http.StatusBadGateway, err: fmt.Errorf("channel %d is not accessible: %w", norm, gerr)}
		}
		input = &tg.InputChannel{ChannelID: channel.ID, AccessHash: channel.AccessHash}
		title = channel.Title
		return nil
	})
	if runErr != nil {
		var apiErr *apiError
		if errors.As(runErr, &apiErr) {
			return nil, "", apiErr
		}
		return nil, "", &apiError{code: http.StatusBadGateway, err: fmt.Errorf("resolve channel %d: %w", norm, runErr)}
	}
	return input, title, nil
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
	runErr := a.telegram.RunWithAuth(ctx, client, "", func(runCtx context.Context) error {
		scanCtx, cancel := context.WithTimeout(runCtx, 30*time.Second)
		defer cancel()
		res, reqErr := client.API().MessagesGetHistory(scanCtx, &tg.MessagesGetHistoryRequest{
			Peer:  peer,
			Limit: limit,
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

// backupChannelDocInfo describes one teldrive backup document found in a channel.
type backupChannelDocInfo struct {
	MessageID int
	Document  *tg.Document
	FileName  string
	Caption   string
	Date      time.Time
}

// downloadBackupDocument downloads a backup document from Telegram into memory.
func (a *apiService) downloadBackupDocument(ctx context.Context, client TelegramClient, doc *tg.Document, logger *zap.Logger) ([]byte, error) {
	if doc == nil {
		return nil, errors.New("missing document")
	}
	if doc.Size > backupChannelMaxSize {
		return nil, fmt.Errorf("backup file too large: %d bytes", doc.Size)
	}
	var data []byte
	err := a.telegram.RunWithAuth(ctx, client, "", func(runCtx context.Context) error {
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

// ---------------------------------------------------------------------------
// Send to channel (async job)
// ---------------------------------------------------------------------------

// BackupSendToChannel starts an async job that builds the backup bundle and
// uploads it to a Telegram channel with the user's MTProto session. It
// returns immediately with a job id; the client polls BackupGetChannelJob so
// long pg_dump + upload phases are never cut by a Cloudflare Tunnel / proxy
// request timeout.
func (a *apiService) BackupSendToChannel(ctx context.Context, req *api.BackupChannelSendRequest) (api.BackupSendToChannelRes, error) {
	userID := auth.User(ctx)
	if userID == 0 {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("not authenticated")}
	}
	if req == nil || req.ChannelId == 0 {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("channelId is required")}
	}
	includeSecrets := req.IncludeSecrets.Or(false)
	includeDBDump := req.IncludeDbDump.Or(false)
	if includeSecrets {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("include_secrets cannot be used when sending to a Telegram channel")}
	}
	channelID, err := normalizeBackupChannelID(req.ChannelId)
	if err != nil {
		return nil, &apiError{code: http.StatusBadRequest, err: err}
	}
	jwtUser := auth.JWTUser(ctx)
	if jwtUser == nil || strings.TrimSpace(jwtUser.TgSession) == "" {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("Telegram session is not available; re-login with Telegram OTP first")}
	}
	tgSession := jwtUser.TgSession

	job := newBackupJob(userID, api.BackupChannelJobKindSend, channelID)
	a.backupJobs.add(job)

	extraCaption := req.Caption.Or("")
	go a.runSendBackupJob(job, userID, tgSession, channelID, includeDBDump, extraCaption)

	return &api.BackupSendToChannelAccepted{JobID: job.id, Kind: job.kind, Status: job.status, Stage: job.stage, ChannelID: api.NewOptInt64(channelID), CreatedAt: api.NewOptDateTime(job.createdAt)}, nil
}

func (a *apiService) runSendBackupJob(job *backupJob, userID int64, tgSession string, channelID int64, includeDBDump bool, extraCaption string) {
	logger := logging.Component("BACKUP").With(
		zap.String("job_id", job.id),
		zap.Int64("user_id", userID),
		zap.Int64("channel_id", channelID),
		zap.Bool("include_db_dump", includeDBDump),
	)
	logger.Info("backup.channel_send_started")
	// Background work must not be tied to any HTTP request context.
	bg := context.Background()

	job.setStage("packaging", 5, "Đang đóng gói bản sao lưu…")

	// Packaging (pg_dump can take a while) is done with a context as the
	// signed-in user (needed by BackupExportWithOptions -> auth.User).
	userCtx := auth.WithUser(bg, userID, tgSession)
	bundle, err := a.BackupExportWithOptions(userCtx, false, includeDBDump)
	if err != nil {
		logger.Error("backup.channel_send_failed", zap.String("stage", "packaging"), zap.Error(err))
		job.fail(errorCodeOf(err, http.StatusInternalServerError), fmt.Errorf("đóng gói: %w", err))
		return
	}
	if int64(len(bundle)) > backupChannelMaxSize {
		job.fail(http.StatusRequestEntityTooLarge, fmt.Errorf("backup bundle too large: %d bytes", len(bundle)))
		return
	}

	now := time.Now().UTC()
	fileName := buildBackupFileName(now, includeDBDump)
	sha := backupBundleSHA256(bundle)
	caption := buildBackupCaption(includeDBDump, now, int64(len(bundle)), sha, extraCaption)
	logger = logger.With(zap.String("file_name", fileName), zap.Int64("size", int64(len(bundle))), zap.String("sha256", sha))

	job.setStage("resolving_channel", 25, "Đang kiểm tra kênh Telegram…")
	jobLogger := logger
	client, err := a.backupChannelClient(tgSession)
	if err != nil {
		logger.Error("backup.channel_send_failed", zap.String("stage", "client"), zap.Error(err))
		job.fail(errorCodeOf(err, http.StatusBadGateway), err)
		return
	}
	inputChannel, channelName, err := a.resolveBackupChannel(bg, client, channelID)
	if err != nil {
		logger.Error("backup.channel_send_failed", zap.String("stage", "resolve_channel"), zap.Error(err))
		job.fail(errorCodeOf(err, http.StatusBadGateway), err)
		return
	}
	channelID = inputChannel.ChannelID

	job.setStage("uploading", 40, fmt.Sprintf("Đang tải lên kênh Telegram (%s)…", channelName))
	var messageID int
	err = a.telegram.RunWithAuth(bg, client, "", func(runCtx context.Context) error {
		uploadCtx, cancel := context.WithTimeout(runCtx, 30*time.Minute)
		defer cancel()

		u := uploader.NewUploader(client.API()).WithThreads(4).WithPartSize(512 * 1024)
		upload, err := u.Upload(uploadCtx, uploader.NewUpload(fileName, bytes.NewReader(bundle), int64(len(bundle))))
		if err != nil {
			return fmt.Errorf("upload backup bundle: %w", err)
		}
		job.setStage("uploading", 80, "Đang gửi bản sao lưu lên kênh…")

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
		jobLogger.Error("backup.channel_send_failed", zap.String("stage", "upload"), zap.Error(err))
		job.fail(http.StatusBadGateway, err)
		return
	}

	_ = a.cache.Set(bg, backupChannelCacheKey(userID), channelID, 0)

	result := &api.BackupChannelSendResult{
		ChannelID: channelID,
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
	job.finish(result, nil)
	jobLogger.Info("backup.channel_send_done", zap.Int("message_id", messageID))
}

func errorCodeOf(err error, fallback int) int {
	var apiErr *apiError
	if errors.As(err, &apiErr) && apiErr.code != 0 {
		return apiErr.code
	}
	return fallback
}

// BackupGetChannelJob returns the current state of a send/restore job owned by
// the signed-in user.
func (a *apiService) BackupGetChannelJob(ctx context.Context, params api.BackupGetChannelJobParams) (*api.BackupChannelJob, error) {
	userID := auth.User(ctx)
	if userID == 0 {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("not authenticated")}
	}
	job, ok := a.backupJobs.get(params.ID)
	if !ok || job.userID != userID {
		return nil, &apiError{code: http.StatusNotFound, err: errors.New("job not found")}
	}
	return job.snapshot(), nil
}

// ---------------------------------------------------------------------------
// Find latest on channel
// ---------------------------------------------------------------------------

// BackupFindLatestOnChannel scans a channel and returns the newest valid
// backup bundle with its metadata.
func (a *apiService) BackupFindLatestOnChannel(ctx context.Context, params api.BackupFindLatestOnChannelParams) (*api.BackupChannelLatest, error) {
	userID := auth.User(ctx)
	if userID == 0 {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("not authenticated")}
	}
	channelID, err := normalizeBackupChannelID(params.ChannelId)
	if err != nil {
		return nil, &apiError{code: http.StatusBadRequest, err: err}
	}
	jwtUser := auth.JWTUser(ctx)
	if jwtUser == nil || strings.TrimSpace(jwtUser.TgSession) == "" {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("Telegram session is not available; re-login with Telegram OTP first")}
	}
	client, err := a.backupChannelClient(jwtUser.TgSession)
	if err != nil {
		return nil, err
	}
	scanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	inputChannel, channelName, err := a.resolveBackupChannel(scanCtx, client, channelID)
	if err != nil {
		return nil, err
	}
	channelID = inputChannel.ChannelID
	limit := backupChannelScanLimit
	if v, ok := params.Limit.Get(); ok && v > 0 {
		limit = v
	}
	docs, err := a.findBackupMessages(scanCtx, client, inputChannel, limit)
	if err != nil {
		return nil, &apiError{code: http.StatusBadGateway, err: err}
	}
	_ = a.cache.Set(scanCtx, backupChannelCacheKey(userID), channelID, 0)

	notFound := func(msg string) *api.BackupChannelLatest {
		out := &api.BackupChannelLatest{
			Found:     false,
			ChannelID: api.NewOptInt64(channelID),
		}
		if msg != "" {
			out.Message.SetTo(msg)
		}
		if channelName != "" {
			out.ChannelName.SetTo(channelName)
		}
		return out
	}

	logger := logging.Component("BACKUP").With(zap.Int64("user_id", userID), zap.Int64("channel_id", channelID))
	var lastErr string
	for i := range docs {
		d := &docs[i]
		if !backupFileNamePattern.MatchString(d.FileName) {
			continue
		}
		if d.Document.Size > backupChannelMaxSize {
			lastErr = fmt.Sprintf("%s: file too large (%d bytes)", d.FileName, d.Document.Size)
			continue
		}
		bundle, sha, ok := a.backupBundles.get(channelID, d.MessageID)
		if !ok {
			bundle, err = a.downloadBackupDocument(scanCtx, client, d.Document, logger)
			if err != nil {
				lastErr = fmt.Sprintf("%s: download failed: %v", d.FileName, err)
				continue
			}
			sha = backupBundleSHA256(bundle)
			if expected := extractCaptionSHA256(d.Caption); expected != "" && expected != sha {
				lastErr = fmt.Sprintf("%s: sha256 mismatch (caption %s, actual %s)", d.FileName, expected, sha)
				continue
			}
			preview, perr := a.BackupPreviewFromReader(scanCtx, bytes.NewReader(bundle))
			if perr != nil || !preview.Compatible {
				lastErr = fmt.Sprintf("%s: invalid bundle: %v", d.FileName, perr)
				continue
			}
			a.backupBundles.put(channelID, d.MessageID, bundle, sha)
		}

		out := &api.BackupChannelLatest{
			Found:     true,
			ChannelID: api.NewOptInt64(channelID),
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

// ---------------------------------------------------------------------------
// Restore from channel (async job)
// ---------------------------------------------------------------------------

// BackupRestoreFromChannel starts an async job that downloads the latest (or
// a specific) backup bundle from a Telegram channel and restores it.
func (a *apiService) BackupRestoreFromChannel(ctx context.Context, req *api.BackupChannelRestoreRequest) (api.BackupRestoreFromChannelRes, error) {
	userID := auth.User(ctx)
	if userID == 0 {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("not authenticated")}
	}
	if req == nil || req.ChannelId == 0 {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("channelId is required")}
	}
	channelID, err := normalizeBackupChannelID(req.ChannelId)
	if err != nil {
		return nil, &apiError{code: http.StatusBadRequest, err: err}
	}
	jwtUser := auth.JWTUser(ctx)
	if jwtUser == nil || strings.TrimSpace(jwtUser.TgSession) == "" {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("Telegram session is not available; re-login with Telegram OTP first")}
	}
	messageID, _ := req.MessageId.Get()
	restoreDB := req.RestoreDbDump.Or(false)

	job := newBackupJob(userID, api.BackupChannelJobKindRestore, channelID)
	a.backupJobs.add(job)
	go a.runRestoreFromChannelJob(job, userID, jwtUser, channelID, messageID, restoreDB)
	return &api.BackupRestoreFromChannelAccepted{JobID: job.id, Kind: job.kind, Status: job.status, Stage: job.stage, ChannelID: api.NewOptInt64(channelID), CreatedAt: api.NewOptDateTime(job.createdAt)}, nil
}

func (a *apiService) runRestoreFromChannelJob(job *backupJob, userID int64, jwtUser *types.JWTClaims, channelID int64, messageID int, restoreDB bool) {
	logger := logging.Component("BACKUP").With(
		zap.String("job_id", job.id),
		zap.Int64("user_id", userID),
		zap.Int64("channel_id", channelID),
		zap.Int("message_id", messageID),
		zap.Bool("restore_db_dump", restoreDB),
	)
	job.setStage("searching", 5, "Đang tìm bản sao lưu trên kênh…")
	bg := context.Background()
	userCtx := auth.WithUser(bg, userID, jwtUser.TgSession)

	client, err := a.backupChannelClient(jwtUser.TgSession)
	if err != nil {
		job.fail(errorCodeOf(err, http.StatusBadGateway), err)
		return
	}
	inputChannel, channelName, err := a.resolveBackupChannel(bg, client, channelID)
	if err != nil {
		job.fail(errorCodeOf(err, http.StatusBadGateway), err)
		return
	}
	channelID = inputChannel.ChannelID
	docs, err := a.findBackupMessages(bg, client, inputChannel, backupChannelScanLimit)
	if err != nil {
		job.fail(http.StatusBadGateway, err)
		return
	}
	var chosen *backupChannelDocInfo
	if messageID > 0 {
		for i := range docs {
			if docs[i].MessageID == messageID {
				chosen = &docs[i]
				break
			}
		}
		if chosen == nil {
			job.fail(http.StatusNotFound, fmt.Errorf("backup message %d not found in channel", messageID))
			return
		}
	} else {
		for i := range docs {
			if backupFileNamePattern.MatchString(docs[i].FileName) {
				chosen = &docs[i]
				break
			}
		}
		if chosen == nil {
			job.fail(http.StatusNotFound, errors.New("no teldrive backup bundle found in channel history"))
			return
		}
	}
	if chosen.Document.Size > backupChannelMaxSize {
		job.fail(http.StatusRequestEntityTooLarge, fmt.Errorf("backup file too large: %d bytes", chosen.Document.Size))
		return
	}

	job.setStage("downloading", 20, fmt.Sprintf("Đang tải %s từ kênh…", chosen.FileName))
	bundle, sha, cached := a.backupBundles.get(channelID, chosen.MessageID)
	if !cached {
		bundle, err = a.downloadBackupDocument(bg, client, chosen.Document, logger)
		if err != nil {
			job.fail(http.StatusBadGateway, err)
			return
		}
		sha = backupBundleSHA256(bundle)
	}
	expected := extractCaptionSHA256(chosen.Caption)
	if expected != "" && expected != sha {
		job.fail(http.StatusBadRequest, fmt.Errorf("checksum mismatch: expected %s, got %s", expected, sha))
		return
	}

	job.setStage("restoring", 60, "Đang khôi phục dữ liệu…")
	preview, err := a.BackupPreviewFromReader(userCtx, bytes.NewReader(bundle))
	if err != nil {
		job.fail(errorCodeOf(err, http.StatusBadRequest), err)
		return
	}
	if !preview.Compatible {
		job.fail(http.StatusBadRequest, fmt.Errorf("backup not compatible: %s", preview.Message))
		return
	}
	if restoreDB && !preview.HasDBDump {
		job.fail(http.StatusBadRequest, errors.New("backup does not contain postgres.dump"))
		return
	}
	restoreCtx := context.WithValue(userCtx, restoreDBDumpKey{}, restoreDB)
	report, err := a.BackupRestore(restoreCtx, bytes.NewReader(bundle))
	if err != nil {
		job.fail(errorCodeOf(err, http.StatusInternalServerError), err)
		return
	}
	_ = channelName
	apiPreview := toAPIBackupPreview(preview)
	result := &api.BackupChannelRestoreResult{
		Preview:   *apiPreview,
		Report:    *toAPIBackupReport(report),
		MessageID: api.NewOptInt(chosen.MessageID),
		FileName:  api.NewOptString(chosen.FileName),
		SHA256:    api.NewOptString(sha),
	}
	job.finish(nil, result)
	logger.Info("backup.channel_restore_done", zap.String("file_name", chosen.FileName))
}
